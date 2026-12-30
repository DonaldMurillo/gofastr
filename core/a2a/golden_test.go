package a2a

import (
	"bufio"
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
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
)

// TestGoldenSendMessage pins the whole frame: camelCase fields,
// ROLE_/TASK_STATE_ enum spelling, metadata stamping, and the agent
// status message carried in both status and history.
func TestGoldenSendMessage(t *testing.T) {
	h := newHarness(t, nil)
	agentMsg := Message{
		MessageID: "gen4", ContextID: "gen3", TaskID: "gen2",
		Role: RoleAgent, Parts: []Part{TextPart("done")},
	}
	wantTask := Task{
		ID:        "gen2",
		ContextID: "gen3",
		Status:    TaskStatus{State: TaskStateCompleted, Message: &agentMsg, Timestamp: ts(t0)},
		History: []Message{
			{
				MessageID: "gen1", ContextID: "gen3", TaskID: "gen2", Role: RoleUser,
				Parts:    []Part{TextPart("hi")},
				Metadata: map[string]any{"skill": "echo"},
			},
			agentMsg,
		},
		Metadata: map[string]any{"gofastr.skill": "echo"},
	}
	status, e, raw := h.call("alice", MethodSendMessage, map[string]any{
		"message": map[string]any{
			"role":     "ROLE_USER",
			"parts":    []any{map[string]any{"text": "hi"}},
			"metadata": map[string]any{"skill": "echo"},
		},
	})
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if e.Error != nil {
		t.Fatalf("error = %+v", e.Error)
	}
	assertJSON(t, "frame", raw, map[string]any{
		"jsonrpc": "2.0",
		"id":      "call-1",
		"result":  SendMessageResponse{Task: &wantTask},
	})
}

// TestGoldenSendRawAndDataParts covers the data and raw part shapes on
// the wire: {"data": …} in, base64 raw out.
func TestGoldenSendRawAndDataParts(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		if err := tc.Artifact(Artifact{
			ArtifactID: "art1", Name: "bin",
			Parts: []Part{RawPart([]byte("bin"), "f.bin", "application/octet-stream")},
		}, false); err != nil {
			return err
		}
		return tc.Complete(TextPart("ok"))
	})
	status, e, raw := h.call("alice", MethodSendMessage, map[string]any{
		"message": map[string]any{
			"role":  "ROLE_USER",
			"parts": []any{map[string]any{"data": map[string]any{"skill": "echo"}}},
		},
	})
	if status != http.StatusOK || e.Error != nil {
		t.Fatalf("status=%d err=%+v body=%s", status, e.Error, raw)
	}
	var resp struct {
		Result SendMessageResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("parse: %v", err)
	}
	task := resp.Result.Task
	// user data part + the agent's Complete message
	if len(task.History) != 2 {
		t.Fatalf("history len = %d, want 2", len(task.History))
	}
	part := task.History[0].Parts[0]
	if part.Kind() != "data" {
		t.Fatalf("user part kind = %q, want data", part.Kind())
	}
	if len(task.Artifacts) != 1 || len(task.Artifacts[0].Parts) != 1 {
		t.Fatalf("artifacts = %+v", task.Artifacts)
	}
	ap := task.Artifacts[0].Parts[0]
	if ap.Kind() != "raw" {
		t.Fatalf("artifact part kind = %q, want raw", ap.Kind())
	}
	// json decodes base64 back to the original bytes…
	if string(ap.Raw) != "bin" {
		t.Fatalf("raw = %q, want bin", ap.Raw)
	}
	// …while the wire form is base64
	if !bytes.Contains(compact(raw), []byte(`"raw":"Ymlu"`)) {
		t.Fatalf("wire carries base64 raw: %s", compact(raw))
	}
}

// TestGoldenGetTaskHistoryLength pins GetTask's result shape and the
// historyLength trim (last N kept).
func TestGoldenGetTaskHistoryLength(t *testing.T) {
	h := newHarness(t, nil)
	task := h.send("alice") // gen1..gen4
	agentLast := Message{
		MessageID: "gen4", ContextID: "gen3", TaskID: "gen2",
		Role: RoleAgent, Parts: []Part{TextPart("done")},
	}
	want := Task{
		ID:        "gen2",
		ContextID: "gen3",
		Status:    TaskStatus{State: TaskStateCompleted, Message: &agentLast, Timestamp: ts(t0)},
		History:   []Message{agentLast},
		Metadata:  map[string]any{"gofastr.skill": "echo"},
	}
	status, e, raw := h.call("alice", MethodGetTask, map[string]any{"id": task.ID, "historyLength": 1})
	if status != http.StatusOK || e.Error != nil {
		t.Fatalf("status=%d err=%+v body=%s", status, e.Error, raw)
	}
	assertJSON(t, "frame", raw, map[string]any{
		"jsonrpc": "2.0",
		"id":      "call-1",
		"result":  want,
	})
}

// TestGoldenListTasksEmpty pins the empty page: tasks is [], and the
// always-present pageSize/totalSize/nextPageToken fields.
func TestGoldenListTasksEmpty(t *testing.T) {
	h := newHarness(t, nil)
	status, e, raw := h.call("alice", MethodListTasks, struct{}{})
	if status != http.StatusOK || e.Error != nil {
		t.Fatalf("status=%d err=%+v body=%s", status, e.Error, raw)
	}
	assertJSON(t, "frame", raw, map[string]any{
		"jsonrpc": "2.0",
		"id":      "call-1",
		"result":  ListTasksResponse{Tasks: []Task{}, PageSize: 50, TotalSize: 0},
	})
	if !bytes.Contains(compact(raw), []byte(`"tasks":[]`)) {
		t.Fatalf(`wire must carry "tasks":[], got %s`, compact(raw))
	}
}

// TestGoldenCancelTask pins CancelTask's result: the CANCELED task with
// a stamped timestamp.
func TestGoldenCancelTask(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		<-ctx.Done()
		return nil
	})
	task := h.send("alice", map[string]any{"returnImmediately": true})
	want := Task{
		ID:        task.ID,
		ContextID: task.ContextID,
		Status:    TaskStatus{State: TaskStateCanceled, Timestamp: ts(t0)},
		History: []Message{{
			MessageID: "gen1", ContextID: task.ContextID, TaskID: task.ID,
			Role: RoleUser, Parts: []Part{TextPart("hi")}, Metadata: map[string]any{"skill": "echo"},
		}},
		Metadata: map[string]any{"gofastr.skill": "echo"},
	}
	status, e, raw := h.call("alice", MethodCancelTask, map[string]any{"id": task.ID})
	if status != http.StatusOK || e.Error != nil {
		t.Fatalf("status=%d err=%+v body=%s", status, e.Error, raw)
	}
	assertJSON(t, "frame", raw, map[string]any{
		"jsonrpc": "2.0",
		"id":      "call-1",
		"result":  SendMessageResponse{Task: &want},
	})
}

// TestGoldenPushConfigMethods pins create/get/list/delete results,
// including the literal {} delete result and the echoed token.
func TestGoldenPushConfigMethods(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Push.AllowPrivate = true })
	task := h.send("alice") // gen1..gen4; task gen2
	if task.ID != "gen2" {
		t.Fatalf("task id = %s, want gen2 (id sequence drifted)", task.ID)
	}

	wantCfg := PushNotificationConfig{
		ID: "gen5", TaskID: "gen2", URL: "https://hooks.example.test/cb",
		Token:          "tok-1",
		Authentication: &AuthenticationInfo{Scheme: "Bearer", Credentials: "sekrit"},
	}
	status, e, raw := h.call("alice", MethodCreateTaskPushNotificationConfig, wantCfg)
	if status != http.StatusOK || e.Error != nil {
		t.Fatalf("create: status=%d err=%+v body=%s", status, e.Error, raw)
	}
	assertJSON(t, "create frame", raw, map[string]any{
		"jsonrpc": "2.0", "id": "call-1", "result": wantCfg,
	})

	_, e, raw = h.call("alice", MethodGetTaskPushNotificationConfig, map[string]any{"taskId": "gen2", "id": "gen5"})
	if e.Error != nil {
		t.Fatalf("get: %+v", e.Error)
	}
	assertJSON(t, "get frame", raw, map[string]any{
		"jsonrpc": "2.0", "id": "call-1", "result": wantCfg,
	})

	_, e, raw = h.call("alice", MethodListTaskPushNotificationConfigs, map[string]any{"taskId": "gen2"})
	if e.Error != nil {
		t.Fatalf("list: %+v", e.Error)
	}
	assertJSON(t, "list frame", raw, map[string]any{
		"jsonrpc": "2.0", "id": "call-1",
		"result": ListTaskPushNotificationConfigsResponse{Configs: []PushNotificationConfig{wantCfg}},
	})

	_, e, raw = h.call("alice", MethodDeleteTaskPushNotificationConfig, map[string]any{"taskId": "gen2", "id": "gen5"})
	if e.Error != nil {
		t.Fatalf("delete: %+v", e.Error)
	}
	assertJSON(t, "delete frame", raw, map[string]any{
		"jsonrpc": "2.0", "id": "call-1", "result": struct{}{},
	})
}

// TestGoldenExtendedCard pins the configured extended card result and
// the not-configured error.
func TestGoldenExtendedCard(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.ExtendedCard = func(_ context.Context, owner string) (map[string]any, error) {
			return map[string]any{"owner": owner, "skills": []string{"echo"}}, nil
		}
	})
	status, e, raw := h.call("alice", MethodGetExtendedAgentCard, struct{}{})
	if status != http.StatusOK || e.Error != nil {
		t.Fatalf("status=%d err=%+v body=%s", status, e.Error, raw)
	}
	assertJSON(t, "frame", raw, map[string]any{
		"jsonrpc": "2.0", "id": "call-1",
		"result": map[string]any{"owner": "alice", "skills": []string{"echo"}},
	})

	plain := newHarness(t, nil)
	_, e, _ = plain.call("alice", MethodGetExtendedAgentCard, struct{}{})
	if e.Error == nil || e.Error.Code != CodeExtendedAgentCardNotConfigured {
		t.Fatalf("err = %+v, want -32007", e.Error)
	}
	if plain.srv.Capabilities().ExtendedAgentCard {
		t.Fatal("Capabilities().ExtendedAgentCard must be false when unset")
	}
	if !h.srv.Capabilities().ExtendedAgentCard {
		t.Fatal("Capabilities().ExtendedAgentCard must be true when set")
	}
}

// TestTimestampFormatMillis pins the …\.\d{3}Z wire form of timestamps.
func TestTimestampFormatMillis(t *testing.T) {
	h := newHarness(t, nil)
	h.srv.now = func() time.Time { return time.Date(2026, 9, 1, 10, 0, 0, 712345678, time.UTC) }
	_, e, raw := h.call("alice", MethodSendMessage, map[string]any{
		"message": map[string]any{
			"role":     "ROLE_USER",
			"parts":    []any{map[string]any{"text": "hi"}},
			"metadata": map[string]any{"skill": "echo"},
		},
	})
	if e.Error != nil {
		t.Fatalf("err=%+v", e.Error)
	}
	re := regexp.MustCompile(`"timestamp":"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z"`)
	if !re.Match(raw) {
		t.Fatalf("timestamp not millisecond UTC form: %s", compact(raw))
	}
}

// TestGoldenSubscribeTerminal pins SubscribeToTask on a settled task:
// exactly one task event, then close.
func TestGoldenSubscribeTerminal(t *testing.T) {
	h := newHarness(t, nil)
	task := h.send("alice")
	r := h.openStream("alice", MethodSubscribeToTask, map[string]any{"id": task.ID})
	e, sr := r.nextResult(2 * time.Second)
	if e.Error != nil {
		t.Fatalf("event error: %+v", e.Error)
	}
	if sr.Task == nil || sr.Task.ID != task.ID || sr.Task.Status.State != TaskStateCompleted {
		t.Fatalf("event = %+v, want completed task", sr)
	}
	r.eof(2 * time.Second)
}

// TestNewServerValidation pins construction refusals.
func TestNewServerValidation(t *testing.T) {
	handler := func(context.Context, TaskContext) error { return nil }
	owner := func(*http.Request) (string, bool) { return "a", true }
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"no skills", Config{Owner: owner}, "at least one skill"},
		{"nil owner", Config{Skills: []Skill{{ID: "s", Handler: handler}}}, "Owner is required"},
		{"nil handler", Config{
			Owner:  owner,
			Skills: []Skill{{ID: "s"}},
		}, "no Handler"},
		{"dup ids", Config{
			Owner: owner,
			Skills: []Skill{
				{ID: "s", Handler: handler},
				{ID: "s", Handler: handler},
			},
		}, "duplicate skill id"},
		{"default page over max", Config{
			Owner: owner,
			Skills: []Skill{
				{ID: "s", Handler: handler},
			},
			DefaultPageSize: 10, MaxPageSize: 5,
		}, "exceeds MaxPageSize"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewServer(tc.cfg)
			if err == nil || !bytes.Contains([]byte(err.Error()), []byte(tc.want)) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

// TestCapabilities pins the advertised capability set.
func TestCapabilities(t *testing.T) {
	h := newHarness(t, nil)
	caps := h.srv.Capabilities()
	if !caps.Streaming || !caps.PushNotifications || caps.ExtendedAgentCard {
		t.Fatalf("caps = %+v", caps)
	}
	off := newHarness(t, func(c *Config) { c.Push.Disable = true })
	if off.srv.Capabilities().PushNotifications {
		t.Fatal("PushNotifications must be false when disabled")
	}
}

// TestSkillsCopy pins registration order and copy semantics.
func TestSkillsCopy(t *testing.T) {
	h := newHarness(t, nil)
	got := h.srv.Skills()
	if len(got) != 1 || got[0].ID != "echo" {
		t.Fatalf("skills = %+v", got)
	}
	got[0].ID = "mutated"
	got[0].Tags[0] = "mutated"
	again := h.srv.Skills()
	if again[0].ID != "echo" || again[0].Tags[0] != "test" {
		t.Fatalf("Skills() leaked internal state: %+v", again[0])
	}
}

// TestStreamWithoutFlusher32004 pins the non-buffering fallback.
func TestStreamWithoutFlusher32004(t *testing.T) {
	h := newHarness(t, nil)
	rec := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, "/", bytes.NewReader([]byte(
		fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":{"message":{"role":"ROLE_USER","parts":[{"text":"hi"}],"metadata":{"skill":"echo"}}}}`, MethodSendStreamingMessage))))
	req.Header.Set("Content-Type", "application/json")
	h.srv.ServeHTTP(nonFlusher{rec}, req)
	var e env
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("parse %s: %v", rec.Body.String(), err)
	}
	if e.Error == nil || e.Error.Code != CodeUnsupportedOperation {
		t.Fatalf("err = %+v, want -32004", e.Error)
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("content type = %q", rec.Header().Get("Content-Type"))
	}
	_, total, err := h.srv.store.ListTasks(context.Background(), "alice", ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("non-streaming response writer left %d task rows behind", total)
	}
	h.srv.mu.Lock()
	activeRuns := len(h.srv.runs)
	h.srv.mu.Unlock()
	if activeRuns != 0 {
		t.Fatalf("non-streaming response writer leaked %d run registrations", activeRuns)
	}
}

// nonFlusher hides the recorder's Flush method behind the bare
// http.ResponseWriter interface, so the server cannot cast to Flusher.
type nonFlusher struct{ http.ResponseWriter }

// t0 is the fixed clock every deterministic test runs under.
var t0 = time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)

func ts(at time.Time) *Timestamp { return &Timestamp{at} }

// idGen hands out "gen1", "gen2", … in call order, so golden frames can
// name the exact ids the server minted.
type idGen struct{ n atomic.Int64 }

func (g *idGen) next() string { return fmt.Sprintf("gen%d", g.n.Add(1)) }

// harness wires a Server with a fixed clock, deterministic ids, an
// X-Owner header principal, one "echo" skill, and a quiet logger.
type harness struct {
	t   *testing.T
	srv *Server
	ts  *httptest.Server
	ids *idGen

	mu      sync.Mutex
	handler Handler
}

// echoHandler is the default skill: complete with "done".
func echoHandler(_ context.Context, t TaskContext) error {
	return t.Complete(TextPart("done"))
}

func newHarness(t *testing.T, mutate func(*Config)) *harness {
	t.Helper()
	h := &harness{t: t, ids: &idGen{}, handler: echoHandler}
	cfg := Config{
		Skills: []Skill{{
			ID:          "echo",
			Name:        "Echo",
			Description: "echo the work",
			Tags:        []string{"test"},
			Handler:     func(ctx context.Context, tc TaskContext) error { return h.current()(ctx, tc) },
		}},
		Owner: func(r *http.Request) (string, bool) {
			if o := r.Header.Get("X-Owner"); o != "" {
				if o == "refuse" {
					return "", false
				}
				return o, true
			}
			return "alice", true
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if mutate != nil {
		mutate(&cfg)
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.now = func() time.Time { return t0 }
	srv.newID = h.ids.next
	srv.keepAlive = 20 * time.Millisecond // keep-alives observable, not slow
	h.srv = srv
	h.ts = httptest.NewServer(srv)
	t.Cleanup(h.ts.Close)
	return h
}

func (h *harness) setHandler(f Handler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handler = f
}

func (h *harness) current() Handler {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.handler
}

// env is the parsed JSON-RPC response envelope.
type env struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *Error          `json:"error"`
}

// call posts one JSON-RPC request and returns the HTTP status plus the
// parsed envelope. id is always "call-N" so goldens can echo it.
func (h *harness) call(owner, method string, params any) (int, *env, []byte) {
	h.t.Helper()
	return h.callID(owner, method, params, "call-1")
}

func (h *harness) callID(owner, method string, params any, id string) (int, *env, []byte) {
	h.t.Helper()
	reqBody := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	if params == nil {
		reqBody["params"] = struct{}{}
	}
	b, err := json.Marshal(reqBody)
	if err != nil {
		h.t.Fatalf("marshal request: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, h.ts.URL, bytes.NewReader(b))
	if err != nil {
		h.t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if owner != "" {
		req.Header.Set("X-Owner", owner)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("call %s: %v", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read %s response: %v", method, err)
	}
	var e env
	if err := json.Unmarshal(raw, &e); err != nil {
		h.t.Fatalf("parse %s response %s: %v", method, raw, err)
	}
	return resp.StatusCode, &e, raw
}

// send posts a SendMessage with a text part routed by metadata and
// returns the task in the result.
func (h *harness) send(owner string, msgs ...any) *Task {
	h.t.Helper()
	params := map[string]any{
		"message": map[string]any{
			"role":  "ROLE_USER",
			"parts": []any{map[string]any{"text": "hi"}},
			"metadata": map[string]any{
				"skill": "echo",
			},
		},
	}
	for _, m := range msgs {
		if cfg, ok := m.(map[string]any); ok {
			params["configuration"] = cfg
		}
	}
	status, e, raw := h.call(owner, MethodSendMessage, params)
	if status != 200 || e.Error != nil {
		h.t.Fatalf("SendMessage: status=%d err=%+v body=%s", status, e.Error, raw)
	}
	var out SendMessageResponse
	if err := json.Unmarshal(e.Result, &out); err != nil {
		h.t.Fatalf("SendMessage result %s: %v", e.Result, err)
	}
	if out.Task == nil {
		h.t.Fatalf("SendMessage result has no task: %s", e.Result)
	}
	return out.Task
}

// sendWithTask posts a SendMessage addressed to an existing task (the
// resume path).
func (h *harness) sendWithTask(owner, taskID, text string) *Task {
	h.t.Helper()
	params := map[string]any{
		"message": map[string]any{
			"taskId": taskID,
			"role":   "ROLE_USER",
			"parts":  []any{map[string]any{"text": text}},
		},
	}
	status, e, raw := h.call(owner, MethodSendMessage, params)
	if status != 200 || e.Error != nil {
		h.t.Fatalf("SendMessage(resume): status=%d err=%+v body=%s", status, e.Error, raw)
	}
	var out SendMessageResponse
	if err := json.Unmarshal(e.Result, &out); err != nil || out.Task == nil {
		h.t.Fatalf("SendMessage(resume) result %s: %v", e.Result, err)
	}
	return out.Task
}

// assertJSON compares got against the canonical re-marshal of want.
func assertJSON(t *testing.T, what string, got []byte, want any) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s: response is not JSON: %s (%v)", what, got, err)
	}
	wb, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("%s: marshal want: %v", what, err)
	}
	if err := json.Unmarshal(wb, &w); err != nil {
		t.Fatalf("%s: unmarshal want: %v", what, err)
	}
	if !jsonEqual(g, w) {
		t.Errorf("%s mismatch\n got: %s\nwant: %s", what, compact(got), wb)
	}
}

func compact(b []byte) []byte {
	var buf bytes.Buffer
	_ = json.Compact(&buf, b)
	return buf.Bytes()
}

// jsonEqual compares decoded values with float normalization.
func jsonEqual(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return bytes.Equal(ab, bb)
}

// sseEvent is one parsed SSE frame.
type sseEvent struct {
	data      string // joined data lines
	dataLines int
	comment   string
}

type sseReader struct {
	t       *testing.T
	resp    *http.Response
	ch      chan sseEvent
	scanErr error
	// rawLines carries every physical line for framing assertions.
	rawLines chan string
}

// openStream posts a streaming method and parses its SSE frames.
func (h *harness) openStream(owner, method string, params any) *sseReader {
	h.t.Helper()
	reqBody := map[string]any{"jsonrpc": "2.0", "id": "call-1", "method": method, "params": params}
	if params == nil {
		reqBody["params"] = struct{}{}
	}
	b, err := json.Marshal(reqBody)
	if err != nil {
		h.t.Fatalf("marshal stream request: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, h.ts.URL, bytes.NewReader(b))
	if err != nil {
		h.t.Fatalf("build stream request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if owner != "" {
		req.Header.Set("X-Owner", owner)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("open %s stream: %v", method, err)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		_ = resp.Body.Close()
		h.t.Fatalf("%s content type = %q, want text/event-stream", method, ct)
	}
	r := &sseReader{t: h.t, resp: resp, ch: make(chan sseEvent, 64), rawLines: make(chan string, 1024)}
	go r.pump()
	h.t.Cleanup(func() { _ = resp.Body.Close() })
	return r
}

func (r *sseReader) pump() {
	sc := bufio.NewScanner(r.resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var data []string
	for sc.Scan() {
		line := sc.Text()
		select {
		case r.rawLines <- line:
		default:
		}
		switch {
		case line == "":
			if len(data) > 0 {
				r.ch <- sseEvent{data: joinData(data), dataLines: len(data)}
				data = nil
			}
		case strings.HasPrefix(line, ":"):
			r.ch <- sseEvent{comment: line}
		case strings.HasPrefix(line, "data: "):
			data = append(data, strings.TrimPrefix(line, "data: "))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(line, "data:"))
		}
	}
	r.scanErr = sc.Err() // nil on clean EOF; surfaced for stall diagnosis
	close(r.ch)
}

func joinData(lines []string) string {
	out := ""
	for i, l := range lines {
		if i > 0 {
			out += "\n"
		}
		out += l
	}
	return out
}

// next waits for the next event or EOF, failing the test on stall.
func (r *sseReader) next(timeout time.Duration) (sseEvent, bool) {
	r.t.Helper()
	select {
	case ev, ok := <-r.ch:
		return ev, ok
	case <-time.After(timeout):
		r.t.Fatalf("SSE stream stalled for %v", timeout)
		return sseEvent{}, false
	}
}

// nextResult waits for the next data event and decodes it as a
// JSON-RPC response whose result is a StreamResponse.
func (r *sseReader) nextResult(timeout time.Duration) (*env, StreamResponse) {
	r.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			r.t.Fatalf("timed out after %v waiting for a data event", timeout)
		}
		ev, ok := r.next(rem)
		if !ok {
			r.t.Fatalf("stream ended before a data event arrived")
		}
		if ev.comment != "" {
			continue
		}
		var e env
		if err := json.Unmarshal([]byte(ev.data), &e); err != nil {
			r.t.Fatalf("event is not a JSON-RPC response: %q (%v)", ev.data, err)
		}
		var sr StreamResponse
		if err := json.Unmarshal(e.Result, &sr); err != nil {
			r.t.Fatalf("event result is not a StreamResponse: %s (%v)", e.Result, err)
		}
		return &e, sr
	}
}

// eof asserts the stream ends within timeout.
func (r *sseReader) eof(timeout time.Duration) {
	r.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remain := time.Until(deadline)
		if remain <= 0 {
			r.t.Fatalf("stream did not close within %v", timeout)
		}
		if _, ok := r.next(remain); !ok {
			return
		}
		// drain trailing keep-alives/comments until the close
	}
}

// waitTask polls GetTask until the task reaches want or the deadline.
func (h *harness) waitTask(owner, id string, want TaskState, timeout time.Duration) *Task {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		_, e, _ := h.call(owner, MethodGetTask, map[string]any{"id": id})
		if e.Error == nil {
			var task Task
			if err := json.Unmarshal(e.Result, &task); err == nil && task.ID != "" && task.Status.State == want {
				return &task
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("task %s never reached %s", id, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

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

// TestSendToTerminalTask32004 pins that a message to a terminal task is
// refused with -32004 naming the state.
func TestSendToTerminalTask32004(t *testing.T) {
	h := newHarness(t, nil)
	task := h.send("alice")
	if task.Status.State != TaskStateCompleted {
		t.Fatalf("setup state = %s", task.Status.State)
	}
	_, e, _ := h.call("alice", MethodSendMessage, map[string]any{
		"message": map[string]any{
			"taskId": task.ID,
			"role":   "ROLE_USER",
			"parts":  []any{map[string]any{"text": "again"}},
			"metadata": map[string]any{
				"skill": "echo",
			},
		},
	})
	if e.Error == nil || e.Error.Code != CodeUnsupportedOperation {
		t.Fatalf("err = %+v, want -32004", e.Error)
	}
	if e.Error != nil && e.Error.Message != "task "+task.ID+" is TASK_STATE_COMPLETED" {
		t.Fatalf("message = %q", e.Error.Message)
	}
}

// TestSendToRunningTask32004 pins the refusal while a run is live.
func TestSendToRunningTask32004(t *testing.T) {
	h := newHarness(t, nil)
	gate := make(chan struct{})
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		<-gate
		return nil
	})
	task := h.send("alice", map[string]any{"returnImmediately": true})
	_, e, _ := h.call("alice", MethodSendMessage, map[string]any{
		"message": map[string]any{
			"taskId": task.ID,
			"role":   "ROLE_USER",
			"parts":  []any{map[string]any{"text": "more"}},
			"metadata": map[string]any{
				"skill": "echo",
			},
		},
	})
	if e.Error == nil || e.Error.Code != CodeUnsupportedOperation {
		t.Fatalf("err = %+v, want -32004", e.Error)
	}
	close(gate)
	h.waitTask("alice", task.ID, TaskStateCompleted, 2*time.Second)
}

// TestCancelTerminalTask32002 pins the not-cancelable refusal.
func TestCancelTerminalTask32002(t *testing.T) {
	h := newHarness(t, nil)
	task := h.send("alice")
	_, e, _ := h.call("alice", MethodCancelTask, map[string]any{"id": task.ID})
	if e.Error == nil || e.Error.Code != CodeTaskNotCancelable {
		t.Fatalf("err = %+v, want -32002", e.Error)
	}
}

// TestCancelRunningTaskCancels pins cancel of a live run: the caller
// gets CANCELED, and the handler's context is done.
func TestCancelRunningTaskCancels(t *testing.T) {
	h := newHarness(t, nil)
	ctxDone := make(chan struct{})
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		<-ctx.Done()
		close(ctxDone)
		return nil
	})
	task := h.send("alice", map[string]any{"returnImmediately": true})
	h.waitTask("alice", task.ID, TaskStateSubmitted, time.Second)

	_, e, raw := h.call("alice", MethodCancelTask, map[string]any{"id": task.ID})
	if e.Error != nil {
		t.Fatalf("cancel: %+v body=%s", e.Error, raw)
	}
	var resp struct {
		Result SendMessageResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if resp.Result.Task == nil || resp.Result.Task.Status.State != TaskStateCanceled {
		t.Fatalf("cancel result = %s", raw)
	}
	select {
	case <-ctxDone:
	case <-time.After(2 * time.Second):
		t.Fatal("handler context was not canceled")
	}
	h.waitTask("alice", task.ID, TaskStateCanceled, 2*time.Second)
}

// TestHandlerWorkingAfterCancelFails is the cancel guard: after
// CancelTask, the run's writes are refused and the STORED task stays
// CANCELED no matter how long the handler keeps calling.
func TestHandlerWorkingAfterCancelFails(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		if err := tc.Working(TextPart("start")); err != nil {
			return err
		}
		<-ctx.Done()
		// Every mutator must now be refused: a handler that ignores
		// cancellation cannot resurrect the task or smuggle writes in.
		var refusals []string
		if err := tc.Working(TextPart("late")); err != nil {
			refusals = append(refusals, "working")
		}
		if err := tc.Artifact(Artifact{ArtifactID: "late", Parts: []Part{TextPart("x")}}, false); err != nil {
			refusals = append(refusals, "artifact")
		}
		if err := tc.Complete(TextPart("late")); err != nil {
			refusals = append(refusals, "complete")
		}
		if len(refusals) != 3 {
			return fmt.Errorf("post-cancel mutators not all refused: %v", refusals)
		}
		return nil
	})
	task := h.send("alice", map[string]any{"returnImmediately": true})
	h.waitTask("alice", task.ID, TaskStateWorking, 2*time.Second)

	if _, e, raw := h.call("alice", MethodCancelTask, map[string]any{"id": task.ID}); e.Error != nil {
		t.Fatalf("cancel: %+v body=%s", e.Error, raw)
	}
	// The run ends without error only if every late call was refused.
	got := h.waitTask("alice", task.ID, TaskStateCanceled, 3*time.Second)
	if got.Status.State != TaskStateCanceled {
		t.Fatalf("stored state = %s, want CANCELED", got.Status.State)
	}
	if len(got.History) != 2 { // user message + "start" agent message, no "late"
		t.Fatalf("history = %d messages, want 2 (late writes must not land)", len(got.History))
	}
}

// TestDoubleCompleteSecondFails pins the terminal guard inside the
// TaskContext: a second terminal transition is an error, and the first
// stands.
func TestDoubleCompleteSecondFails(t *testing.T) {
	h := newHarness(t, nil)
	second := make(chan error, 1)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		if err := tc.Complete(TextPart("first")); err != nil {
			return err
		}
		second <- tc.Complete(TextPart("second"))
		return nil
	})
	task := h.send("alice")
	select {
	case err := <-second:
		if err == nil {
			t.Fatal("second Complete must fail")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not finish")
	}
	got := h.waitTask("alice", task.ID, TaskStateCompleted, time.Second)
	if len(got.History) != 2 { // user + first
		t.Fatalf("history = %d, want 2", len(got.History))
	}
}

func TestWorkingBlockedOnlyAfterPersistedPause(t *testing.T) {
	store := &conflictOnceStore{MemoryStore: NewMemoryStore()}
	h := newHarness(t, func(cfg *Config) { cfg.Store = store })
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		store.armed.Store(true)
		if err := tc.RequireInput(TextPart("discard")); !errors.Is(err, errConcurrentChange) {
			return fmt.Errorf("expected pause conflict, got %v", err)
		}
		if err := tc.Working(TextPart("retrying")); err != nil {
			t.Errorf("Working after refused pause: %v", err)
			return err
		}
		if err := tc.RequireInput(TextPart("more?")); err != nil {
			return err
		}
		if err := tc.Working(); err == nil {
			t.Error("Working succeeded after committed pause")
		}
		return nil
	})
	task := h.send("alice")
	if task.Status.State != TaskStateInputRequired || statusText(task) != "more?" || len(task.History) != 3 {
		t.Fatalf("want user, working and committed pause, got %+v", task)
	}
}

// TestResumeFromInputRequired pins the resume path: the handler runs a
// second time with the new message, sees the prior history, and the
// final state is COMPLETED.
func TestResumeFromInputRequired(t *testing.T) {
	h := newHarness(t, nil)
	runs := 0
	historySeen := make(chan int, 2)
	msgSeen := make(chan string, 2)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		runs++
		historySeen <- len(tc.Task().History)
		msgSeen <- *tc.Message().Parts[0].Text
		if runs == 1 {
			return tc.RequireInput(TextPart("need input"))
		}
		return tc.Complete(TextPart("resumed"))
	})
	task := h.send("alice")
	if task.Status.State != TaskStateInputRequired {
		t.Fatalf("first run state = %s, want INPUT_REQUIRED", task.Status.State)
	}
	task2 := h.sendWithTask("alice", task.ID, "the answer")
	if task2.Status.State != TaskStateCompleted {
		t.Fatalf("resume state = %s, want COMPLETED", task2.Status.State)
	}
	if runs != 2 {
		t.Fatalf("handler ran %d times, want 2", runs)
	}
	// FIFO: first value is run 1's, second is run 2's. Run 2 sees the
	// prior history (user + "need input") plus its own message.
	<-historySeen
	if n := <-historySeen; n != 3 {
		t.Fatalf("second run saw %d history messages, want 3", n)
	}
	<-msgSeen // run 1's message ("hi") comes out first
	if m := <-msgSeen; m != "the answer" {
		t.Fatalf("second run message = %q", m)
	}
}

// TestReturnImmediatelySubmits pins the deferred run: the response is
// the SUBMITTED task while the handler is still blocked.
func TestReturnImmediatelySubmits(t *testing.T) {
	h := newHarness(t, nil)
	gate := make(chan struct{})
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		<-gate
		return nil
	})
	task := h.send("alice", map[string]any{"returnImmediately": true})
	if task.Status.State != TaskStateSubmitted {
		t.Fatalf("state = %s, want SUBMITTED before the handler finishes", task.Status.State)
	}
	close(gate)
	h.waitTask("alice", task.ID, TaskStateCompleted, 2*time.Second)
}

// TestTimeoutFails pins the TaskTimeout ceiling.
func TestTimeoutFails(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.TaskTimeout = 30 * time.Millisecond })
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		<-ctx.Done() // let the deadline hit
		return ctx.Err()
	})
	task := h.send("alice")
	if task.Status.State != TaskStateFailed {
		t.Fatalf("state = %s, want FAILED", task.Status.State)
	}
	if task.Status.Message == nil || task.Status.Message.Parts[0].Text == nil || *task.Status.Message.Parts[0].Text != "task timed out" {
		t.Fatalf("failure message = %+v, want 'task timed out'", task.Status.Message)
	}
}

// A handler that outlives TaskTimeout and then completes still fails
// with "task timed out": the ceiling is the run's, not the handler's to
// ignore, and the late Complete is refused.
func TestCompleteAfterTimeoutFails(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.TaskTimeout = 30 * time.Millisecond })
	late := make(chan error, 1)
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		<-ctx.Done()
		err := tc.Complete(TextPart("late"))
		late <- err
		return err
	})
	task := h.send("alice")
	if err := <-late; err == nil {
		t.Error("Complete after the deadline succeeded")
	}
	if task.Status.State != TaskStateFailed {
		t.Fatalf("state = %s, want FAILED", task.Status.State)
	}
	if task.Status.Message == nil || task.Status.Message.Parts[0].Text == nil || *task.Status.Message.Parts[0].Text != "task timed out" {
		t.Fatalf("failure message = %+v, want 'task timed out'", task.Status.Message)
	}
}

// TestHandlerErrorIsGeneric pins the no-errleak posture: a non-*Error
// handler failure is FAILED with a generic message, while an *Error
// keeps its own text.
func TestHandlerErrorIsGeneric(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		return errors.New("dsn postgres://u:sekrit@db/internal leaked?")
	})
	task := h.send("alice")
	if msg := statusText(task); msg != "skill handler failed" {
		t.Fatalf("message = %q, want generic", msg)
	}

	h2 := newHarness(t, nil)
	h2.setHandler(func(_ context.Context, tc TaskContext) error {
		return Errorf(CodeInvalidAgentResponse, "chosen message")
	})
	task2 := h2.send("alice")
	if msg := statusText(task2); msg != "chosen message" {
		t.Fatalf("*Error message = %q, want the handler's own", msg)
	}
}

func statusText(task *Task) string {
	if task.Status.Message == nil || len(task.Status.Message.Parts) == 0 || task.Status.Message.Parts[0].Text == nil {
		return ""
	}
	return *task.Status.Message.Parts[0].Text
}

// TestHandlerPanicFails pins panic recovery: FAILED with a generic
// message, run cleaned up.
func TestHandlerPanicFails(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		panic("boom: internal /etc/passrd path")
	})
	task := h.send("alice")
	if task.Status.State != TaskStateFailed {
		t.Fatalf("state = %s, want FAILED", task.Status.State)
	}
	if msg := statusText(task); msg != "skill handler failed" {
		t.Fatalf("message = %q, want generic", msg)
	}
}

// TestRoutingMissRejected pins the router-miss shape: a REJECTED task
// (not a JSON-RPC error) whose status message says no skill was named,
// without listing the registered ones.
func TestRoutingMissRejected(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.Skills = append(c.Skills, Skill{ID: "other", Name: "Other", Handler: func(context.Context, TaskContext) error { return nil }})
	})
	status, e, raw := h.call("alice", MethodSendMessage, map[string]any{
		"message": map[string]any{
			"role":  "ROLE_USER",
			"parts": []any{map[string]any{"text": "hi"}},
		},
	})
	if status != 200 || e.Error != nil {
		t.Fatalf("status=%d err=%+v body=%s", status, e.Error, raw)
	}
	var resp struct {
		Result SendMessageResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("parse: %v", err)
	}
	task := resp.Result.Task
	if task == nil || task.Status.State != TaskStateRejected {
		t.Fatalf("task = %+v, want REJECTED", task)
	}
	if msg := statusText(task); msg != "the message names no skill" {
		t.Fatalf("message = %q", msg)
	}
}

// TestInvalidMessages32002 pins message validation.
func TestInvalidMessages32002(t *testing.T) {
	h := newHarness(t, nil)
	cases := []struct {
		name string
		msg  map[string]any
	}{
		{"agent role", map[string]any{"role": "ROLE_AGENT", "parts": []any{map[string]any{"text": "x"}}}},
		{"no parts", map[string]any{"role": "ROLE_USER", "parts": []any{}}},
		{"empty part", map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"filename": "x"}}}},
		{"two-contents part", map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"text": "x", "url": "https://x"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, e, _ := h.call("alice", MethodSendMessage, map[string]any{"message": tc.msg})
			if e.Error == nil || e.Error.Code != CodeInvalidParams {
				t.Fatalf("err = %+v, want -32602", e.Error)
			}
		})
	}
	_, e, _ := h.call("alice", MethodSendMessage, map[string]any{})
	if e.Error == nil || e.Error.Code != CodeInvalidParams {
		t.Fatalf("missing message: err = %+v, want -32602", e.Error)
	}
}

func TestExtendedCardFailuresAreMappedToJSONRPCErrors(t *testing.T) {
	var card map[string]any
	var cardErr error
	h := newHarness(t, func(c *Config) {
		c.ExtendedCard = func(context.Context, string) (map[string]any, error) { return card, cardErr }
	})
	for _, tc := range []struct {
		name     string
		card     map[string]any
		err      error
		params   any
		wantCode int
		wantMsg  string
	}{
		{"protocol error passes through", nil, Errorf(CodeInvalidRequest, "card refused"), struct{}{}, CodeInvalidRequest, "card refused"},
		{"other errors are hidden", nil, errors.New("db password leaked"), struct{}{}, CodeInternalError, "internal error"},
		{"unencodable card is hidden", map[string]any{"bad": make(chan int)}, nil, struct{}{}, CodeInternalError, "internal error"},
		{"params must be an object", map[string]any{"name": "x"}, nil, []int{1}, CodeInvalidParams, ""},
	} {
		card, cardErr = tc.card, tc.err
		_, e, raw := h.call("alice", MethodGetExtendedAgentCard, tc.params)
		if e.Error == nil || e.Error.Code != tc.wantCode || (tc.wantMsg != "" && e.Error.Message != tc.wantMsg) || e.Result != nil || bytes.Contains(raw, []byte("password")) {
			t.Errorf("%s: body=%s, want error %d %q", tc.name, raw, tc.wantCode, tc.wantMsg)
		}
	}
}

func TestHandlerSeesItsRequestAndCanFail(t *testing.T) {
	h := newHarness(t, nil)
	var viaTask, viaCtx string
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		viaTask = tc.Request().Header.Get("X-Owner")
		if r, ok := RequestFromContext(ctx); ok {
			viaCtx = r.Header.Get("X-Owner")
		}
		return tc.Fail(TextPart("could not do it"))
	})
	task := h.send("carol")
	if task.Status.State != TaskStateFailed || statusText(task) != "could not do it" || viaTask != "carol" || viaCtx != "carol" {
		t.Fatalf("state=%s text=%q request owner via task=%q via ctx=%q", task.Status.State, statusText(task), viaTask, viaCtx)
	}
	if r, ok := RequestFromContext(context.Background()); ok || r != nil {
		t.Fatalf("RequestFromContext on a bare context = %v, %v", r, ok)
	}
}
