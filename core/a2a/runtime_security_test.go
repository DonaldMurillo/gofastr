package a2a

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

func otherSkill(c *Config) {
	c.Skills = append(c.Skills, Skill{ID: "other", Name: "Other", Handler: func(context.Context, TaskContext) error { return nil }})
}

func TestCustomRouterUnknownSkillRejected(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		otherSkill(c)
		c.Router = func(context.Context, *Message, []Skill) (string, error) { return "ghost", nil }
	})
	if task := h.send("alice"); task.Status.State != TaskStateRejected || statusText(task) != `no skill named "ghost"` {
		t.Fatalf("state=%s msg=%q", task.Status.State, statusText(task))
	}
}

func TestResumeWithoutSkillRejected(t *testing.T) {
	h := newHarness(t, otherSkill)
	h.setHandler(func(_ context.Context, tc TaskContext) error { return tc.RequireInput(TextPart("more?")) })
	id := h.send("alice").ID
	h.waitTask("alice", id, TaskStateInputRequired, time.Second)
	delete(h.srv.byID, "echo")
	if task := h.sendWithTask("alice", id, "here"); task.Status.State != TaskStateRejected || statusText(task) != `no skill named "echo"` {
		t.Fatalf("state=%s msg=%q", task.Status.State, statusText(task))
	}
}

func TestA2AInvokeRedPanicScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	h := newHarness(t, func(c *Config) { c.Logger = slog.New(sink) })
	h.setHandler(func(context.Context, TaskContext) error { panic("boom \x1b]0;pwned \u202e and \u009bCSI") })
	if task := h.send("alice"); task.Status.State != TaskStateFailed {
		t.Fatalf("state=%s", task.Status.State)
	}
	got := sink.Get("panic")
	if got == "" || !strings.Contains(got, "boom") || !strings.Contains(got, "pwned") {
		t.Fatalf("panic attr=%q", got)
	}
	for _, bad := range []string{"\x1b", "\u202e", "\u009b"} {
		if strings.Contains(got, bad) {
			t.Errorf("SECURITY: [a2a-invoke-panic-scrub] raw %q in %q", bad, got)
		}
	}
}

func TestShutdownCancelsAndWaitsForRuns(t *testing.T) {
	h := newHarness(t, nil)
	started, returned := make(chan struct{}), make(chan struct{})
	h.setHandler(func(ctx context.Context, _ TaskContext) error {
		close(started)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		close(returned)
		return ctx.Err()
	})
	task := h.send("alice", map[string]any{"returnImmediately": true})
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h.srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-returned:
	default:
		t.Fatal("Shutdown returned early")
	}
	h.waitTask("alice", task.ID, TaskStateCanceled, time.Second)
	if _, e, raw := h.call("alice", MethodSendMessage, map[string]any{
		"message": map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"text": "late"}}, "metadata": map[string]any{"skill": "echo"}},
	}); e.Error == nil || e.Error.Code != CodeUnsupportedOperation {
		t.Fatalf("post-shutdown send=%s", raw)
	}
}

func TestShutdownHonoursItsDeadline(t *testing.T) {
	h := newHarness(t, nil)
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	h.setHandler(func(context.Context, TaskContext) error { close(started); <-release; return nil })
	h.send("alice", map[string]any{"returnImmediately": true})
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := h.srv.Shutdown(ctx); err != context.DeadlineExceeded {
		t.Fatalf("Shutdown=%v want DeadlineExceeded", err)
	}
}

type countingTaskStore struct {
	Store
	updates atomic.Int64
}

func (s *countingTaskStore) UpdateTask(ctx context.Context, r *TaskRecord) error {
	s.updates.Add(1)
	return s.Store.UpdateTask(ctx, r)
}

func runWorkingNoopWriteCheck(t *testing.T, base Store) {
	t.Helper()
	store := &countingTaskStore{Store: base}
	h := newHarness(t, func(cfg *Config) { cfg.Store = store })
	h.setHandler(func(ctx context.Context, task TaskContext) error {
		if err := task.Working(DataPart(map[string]any{"count": int(7), "fraction": 2.5})); err != nil {
			return err
		}
		before, err := store.GetTask(ctx, task.Owner(), task.Task().ID)
		if err != nil {
			return err
		}
		writes := store.updates.Load()
		for range 4 {
			if err := task.Working(TextPart("heartbeat")); err != nil {
				return err
			}
		}
		after, err := store.GetTask(ctx, task.Owner(), task.Task().ID)
		if err != nil {
			return err
		}
		if store.updates.Load() != writes || !reflect.DeepEqual(before, after) {
			t.Errorf("repeated Working wrote %d times", store.updates.Load()-writes)
		}
		return task.Complete(TextPart("done"))
	})
	if task := h.send("alice"); task.Status.State != TaskStateCompleted {
		t.Fatalf("state=%s", task.Status.State)
	}
}

func TestWorkingSkipsRepeatedWrites(t *testing.T) {
	for _, ctor := range storeConstructors(t) {
		t.Run(ctor.name, func(t *testing.T) { runWorkingNoopWriteCheck(t, ctor.new(t)) })
	}
}

func TestSilentTaskChangesPersist(t *testing.T) {
	h := newHarness(t, nil)
	r := rec("alice", "task", string(TaskStateWorking), t0)
	mustOK(t, h.srv.store.CreateTask(context.Background(), r))
	runner := newTaskRun(h.srv, r, nil, nil, "alice")
	if err := runner.mutate(func(task *Task) (*StreamResponse, error) { task.Metadata["progress"] = "changed"; return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if stored, err := h.srv.store.GetTask(context.Background(), "alice", "task"); err != nil || stored.Version != 1 || stored.Task.Metadata["progress"] != "changed" {
		t.Fatalf("stored=%+v %v", stored, err)
	}
}

func TestTaskRowsBoundedForOneOwner(t *testing.T) {
	rec := newPushRecorder(t, nil)
	h := newHarness(t, func(c *Config) { c.Push.AllowPrivate = true })
	var configTaskID string
	for i := range 200 {
		task := h.send("mallory")
		if task.Status.State != TaskStateCompleted {
			t.Fatalf("task %d state=%s", i, task.Status.State)
		}
		configTaskID = task.ID
	}
	for i := range 100 {
		if status, e, raw := h.call("mallory", MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": configTaskID, "url": rec.srv.URL + "/hook"}); status != 200 || e.Error != nil {
			t.Fatalf("push %d: %d %s", i, status, raw)
		}
	}
	_, e, _ := h.call("mallory", MethodListTasks, map[string]any{"pageSize": 1})
	var list ListTasksResponse
	_ = json.Unmarshal(e.Result, &list)
	_, e, _ = h.call("mallory", MethodListTaskPushNotificationConfigs, map[string]any{"taskId": configTaskID})
	var cfgs struct {
		Configs []PushNotificationConfig `json:"configs"`
	}
	_ = json.Unmarshal(e.Result, &cfgs)
	if list.TotalSize > defaultTerminalTaskRetention || len(cfgs.Configs) > defaultMaxPushConfigsPerTask {
		t.Errorf("SECURITY: [a2a-rows] tasks=%d configs=%d", list.TotalSize, len(cfgs.Configs))
	}
}

func TestArtifactAppendEventCarriesDelta(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		if err := tc.Artifact(Artifact{ArtifactID: "a1", Parts: []Part{TextPart("one")}}, false); err != nil {
			return err
		}
		if err := tc.Artifact(Artifact{ArtifactID: "a1", Parts: []Part{TextPart("two")}}, true); err != nil {
			return err
		}
		return tc.Complete()
	})
	r := h.openStream("alice", MethodSendStreamingMessage, streamSendParams(""))
	_, sr := r.nextResult(2 * time.Second)
	_, first := r.nextResult(2 * time.Second)
	_, second := r.nextResult(2 * time.Second)
	if first.ArtifactUpdate == nil || first.ArtifactUpdate.Append || len(first.ArtifactUpdate.Artifact.Parts) != 1 ||
		second.ArtifactUpdate == nil || !second.ArtifactUpdate.Append || len(second.ArtifactUpdate.Artifact.Parts) != 1 || *second.ArtifactUpdate.Artifact.Parts[0].Text != "two" {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	if got := h.waitTask("alice", sr.Task.ID, TaskStateCompleted, 2*time.Second); len(got.Artifacts) != 1 || len(got.Artifacts[0].Parts) != 2 {
		t.Fatalf("stored=%+v", got.Artifacts)
	}
}

func TestArtifactEmptyAppendUsesRequiredArrays(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(_ context.Context, task TaskContext) error {
		if err := task.Artifact(Artifact{ArtifactID: "empty"}, false); err != nil {
			return err
		}
		if err := task.Artifact(Artifact{ArtifactID: "empty"}, true); err != nil {
			return err
		}
		return task.Complete()
	})
	stream := h.openStream("alice", MethodSendStreamingMessage, streamSendParams(""))
	_, snap := stream.nextResult(2 * time.Second)
	for i := range 2 {
		if _, ev := stream.nextResult(2 * time.Second); ev.ArtifactUpdate == nil || ev.ArtifactUpdate.Artifact.Parts == nil {
			t.Errorf("event %d nil parts", i)
		}
	}
	if stored := h.waitTask("alice", snap.Task.ID, TaskStateCompleted, 2*time.Second); len(stored.Artifacts) != 1 || stored.Artifacts[0].Parts == nil {
		t.Fatalf("stored=%+v", stored.Artifacts)
	}
}

func TestArtifactAppendNormalizesLegacyNilParts(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(_ context.Context, task TaskContext) error {
		run := task.(*taskRun)
		run.mu.Lock()
		run.rec.Task.Artifacts = []Artifact{{ArtifactID: "legacy"}}
		run.mu.Unlock()
		if err := task.Artifact(Artifact{ArtifactID: "legacy", Parts: []Part{}}, true); err != nil {
			return err
		}
		return task.Complete()
	})
	if task := h.send("alice"); len(task.Artifacts) != 1 || task.Artifacts[0].Parts == nil {
		t.Fatalf("artifacts=%+v", task.Artifacts)
	}
}

type tierBlindStore struct{ Store }

func (s tierBlindStore) ListTasks(ctx context.Context, owner string, q ListQuery) ([]*TaskRecord, int, error) {
	q.Scoped, q.Tenanted = false, false
	return s.Store.ListTasks(ctx, owner, q)
}

func TestSweepPausedTrimStaysInTierOverBlindStore(t *testing.T) {
	h := tierHarness(t, tierBlindStore{NewMemoryStore()}, -1, 2)
	h.setHandler(func(_ context.Context, tc TaskContext) error { return tc.RequireInput(TextPart("more?")) })
	kept := []string{h.send("alice@A").ID, h.send("alice@A").ID}
	for range 3 {
		h.send("alice@B")
	}
	for _, id := range kept {
		if state, ok := h.taskState("alice@A", id); !ok || state != TaskStateInputRequired {
			t.Errorf("SECURITY: %s=%q(%v)", id, state, ok)
		}
	}
}

func TestSweepFirstAppendIsNotADelta(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		if err := tc.Artifact(Artifact{ArtifactID: "fresh", Parts: []Part{TextPart("one")}}, true); err != nil {
			return err
		}
		return tc.Complete()
	})
	r := h.openStream("alice", MethodSendStreamingMessage, streamSendParams(""))
	r.nextResult(2 * time.Second)
	if _, ev := r.nextResult(2 * time.Second); ev.ArtifactUpdate == nil || ev.ArtifactUpdate.Append {
		t.Fatalf("ev=%+v", ev)
	}
}

func TestSweepInternalHostNamesRefused(t *testing.T) {
	for _, raw := range []string{"https://localhost/hook", "https://api.localhost/hook", "https://db.corp.internal/hook", "https://metadata.google.internal/computeMetadata"} {
		if err := validatePushURL(raw, false, false); err == nil {
			t.Errorf("%q accepted", raw)
		}
	}
}

func TestSweepTimestampKeepsZeroMillis(t *testing.T) {
	if b, err := json.Marshal(Timestamp{time.Date(2026, 9, 1, 10, 0, 0, 0, time.FixedZone("x", 3600))}); err != nil || string(b) != `"2026-09-01T09:00:00.000Z"` {
		t.Fatalf("b=%s err=%v", b, err)
	}
}

func TestSweepSuppliedClientNeverFollowsRedirects(t *testing.T) {
	var hits int
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer redirect.Close()
	p := newPusher(PushOptions{Client: &http.Client{}, AllowPrivate: true}, nil)
	if err := p.post(PushNotificationConfig{URL: redirect.URL, Token: "tok"}, []byte(`{}`)); err == nil || hits != 0 {
		t.Fatalf("err=%v hits=%d", err, hits)
	}
}

type staleTrimStore struct{ Store }

func (staleTrimStore) TrimTerminalTasks(context.Context, string, int) error       { return nil }
func (staleTrimStore) TrimPushConfigs(context.Context, string, string, int) error { return nil }

type pushOnlyTrimStore struct{ Store }

func (pushOnlyTrimStore) TrimPushConfigs(context.Context, string, string, int) error { return nil }

type noTrimStore struct{ Store }
type currentTrimStore struct{ *MemoryStore }

func staleCfg(store Store) Config {
	return Config{Skills: []Skill{{ID: "echo", Name: "Echo", Handler: echoHandler}}, Owner: func(*http.Request) (string, bool) { return "u", true }, Store: store}
}

func TestStaleTrimmerRefused(t *testing.T) {
	for name, store := range map[string]Store{"old TrimTerminalTasks": staleTrimStore{NewMemoryStore()}, "push trim only": pushOnlyTrimStore{NewMemoryStore()}} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewServer(staleCfg(store)); err == nil || !strings.Contains(err.Error(), "TrimTerminalTasks(ctx context.Context, owner string, tier RetentionTier, keep int) error") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestStaleTrimmerAllowedWhenRetentionOff(t *testing.T) {
	cfg := staleCfg(staleTrimStore{NewMemoryStore()})
	cfg.TerminalTaskRetention, cfg.MaxPushConfigsPerTask = -1, -1
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.Shutdown(context.Background())
}

func TestNoTrimmerStoreAllowed(t *testing.T) {
	srv, err := NewServer(staleCfg(noTrimStore{NewMemoryStore()}))
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.Shutdown(context.Background())
}

func TestStaleTrimmerRefusedWithPushBoundOn(t *testing.T) {
	cfg := staleCfg(staleTrimStore{NewMemoryStore()})
	cfg.TerminalTaskRetention = -1
	if _, err := NewServer(cfg); err == nil {
		t.Fatal("accepted stale store with push bound on")
	}
}

func TestStaleTrimmerRefusedWithTaskBoundOn(t *testing.T) {
	cfg := staleCfg(staleTrimStore{NewMemoryStore()})
	cfg.MaxPushConfigsPerTask = -1
	if _, err := NewServer(cfg); err == nil {
		t.Fatal("accepted stale store with task bound on")
	}
}

func TestCurrentTrimmerAllowed(t *testing.T) {
	srv, err := NewServer(staleCfg(currentTrimStore{NewMemoryStore()}))
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.Shutdown(context.Background())
}

type textBindStore struct {
	Store
	calls atomic.Int64
}

func (s *textBindStore) GetTask(ctx context.Context, o, id string) (*TaskRecord, error) {
	s.calls.Add(1)
	return s.Store.GetTask(ctx, o, id)
}
func (s *textBindStore) CreateTask(ctx context.Context, r *TaskRecord) error {
	s.calls.Add(1)
	return s.Store.CreateTask(ctx, r)
}
func (s *textBindStore) CreatePushConfig(ctx context.Context, r *PushConfigRecord) error {
	s.calls.Add(1)
	return s.Store.CreatePushConfig(ctx, r)
}
func (s *textBindStore) ListTasks(ctx context.Context, o string, q ListQuery) ([]*TaskRecord, int, error) {
	s.calls.Add(1)
	return s.Store.ListTasks(ctx, o, q)
}

func TestTaskTextRefusedBeforeStore(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Push.AllowPrivate = true })
	task := h.send("alice")
	store := &textBindStore{Store: h.srv.store}
	h.srv.store = store
	for _, invalid := range []string{"bad\x00id", "\x00different", "other\x00"} {
		msg := func(field string) map[string]any {
			return map[string]any{"message": map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"text": "hello"}}, field: invalid}}
		}
		for _, c := range []struct {
			method string
			params map[string]any
		}{
			{MethodGetTask, map[string]any{"id": invalid}},
			{MethodCancelTask, map[string]any{"id": invalid}},
			{MethodSubscribeToTask, map[string]any{"id": invalid}},
			{MethodSendMessage, msg("taskId")},
			{MethodSendMessage, msg("contextId")},
			{MethodListTasks, map[string]any{"contextId": invalid}},
			{MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": invalid, "url": "https://8.8.8.8/hook"}},
			{MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "id": invalid, "url": "https://8.8.8.8/hook"}},
			{MethodGetTaskPushNotificationConfig, map[string]any{"taskId": invalid, "id": "p1"}},
			{MethodGetTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "id": invalid}},
			{MethodDeleteTaskPushNotificationConfig, map[string]any{"taskId": invalid, "id": "p1"}},
			{MethodDeleteTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "id": invalid}},
			{MethodListTaskPushNotificationConfigs, map[string]any{"taskId": invalid}},
			{MethodSendMessage, map[string]any{"message": map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"text": "hello"}}}, "configuration": map[string]any{"taskPushNotificationConfig": map[string]any{"id": invalid, "url": "https://8.8.8.8/hook"}}}},
		} {
			store.calls.Store(0)
			_, res, raw := h.call("alice", c.method, c.params)
			data, _ := res.Error.Data.(map[string]any)
			fields, _ := data["fields"].(map[string]any)
			if res.Error == nil || res.Error.Code != CodeInvalidParams || len(fields) != 1 || store.calls.Load() != 0 {
				t.Errorf("%s: calls=%d raw=%s", c.method, store.calls.Load(), raw)
			}
		}
	}
}

func TestInboundRefusesInvalidUTF8IDs(t *testing.T) {
	h := newHarness(t, nil)
	for _, invalid := range []string{"id\xff", "id\xe2\x82"} {
		for _, m := range []*Message{
			{Role: RoleUser, Parts: []Part{TextPart("hi")}, TaskID: invalid},
			{Role: RoleUser, Parts: []Part{TextPart("hi")}, ContextID: invalid},
		} {
			if h.srv.validateInbound(&SendMessageRequest{Message: m}) == nil {
				t.Errorf("accepted invalid id %+v", m)
			}
		}
	}
}

func TestRawInvalidUTF8BodyRefused(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Push.AllowPrivate = true })
	task := h.send("alice")
	store := &textBindStore{Store: h.srv.store}
	h.srv.store = store
	post := func(id string) (int, []byte) {
		body := `{"jsonrpc":"2.0","id":"call-1","method":"` + MethodCreateTaskPushNotificationConfig + `","params":{"taskId":"` + task.ID + `","id":"` + id + `","url":"https://8.8.8.8/hook"}}`
		req, _ := http.NewRequest(http.MethodPost, h.ts.URL, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Owner", "alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}
	if code, raw := post("p\xff"); code != http.StatusBadRequest || !strings.Contains(string(raw), `"code":-32700`) || store.calls.Load() != 0 {
		t.Fatalf("raw \\xff: %d %s calls=%d", code, raw, store.calls.Load())
	}
	if code, raw := post("p"); code != http.StatusOK || strings.Contains(string(raw), `"error"`) {
		t.Fatalf("real U+FFFD: %d %s", code, raw)
	}
}

type finalizePanicStore struct {
	Store
	armed atomic.Bool
}

func (s *finalizePanicStore) UpdateTask(ctx context.Context, r *TaskRecord) error {
	if s.armed.Load() {
		panic("store-detail-from-finalize")
	}
	return s.Store.UpdateTask(ctx, r)
}

func TestFinalizeStorePanicContained(t *testing.T) {
	st, logs := &finalizePanicStore{Store: NewMemoryStore()}, &lockedBuffer{}
	st.armed.Store(true)
	h := newHarness(t, func(c *Config) { c.Store, c.Logger = st, slog.New(slog.NewTextHandler(logs, nil)) })
	h.setHandler(func(context.Context, TaskContext) error { return nil })
	h.send("alice")
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		h.srv.mu.Lock()
		live := len(h.srv.runs)
		h.srv.mu.Unlock()
		if live == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run still registered")
		}
	}
	if !strings.Contains(logs.String(), "run finalize panicked") {
		t.Errorf("missing panic log: %s", logs.String())
	}
	st.armed.Store(false)
	h.setHandler(echoHandler)
	if task := h.send("alice"); task.Status.State != TaskStateCompleted {
		t.Fatalf("post-panic=%s", task.Status.State)
	}
}

type panicTransport struct{ calls atomic.Int32 }

func (p *panicTransport) RoundTrip(*http.Request) (*http.Response, error) {
	p.calls.Add(1)
	panic("transport-detail-from-push")
}

func TestPushClientPanicContained(t *testing.T) {
	rt, logs := &panicTransport{}, &lockedBuffer{}
	h := newHarness(t, func(c *Config) {
		c.Push = PushOptions{AllowPrivate: true, Client: &http.Client{Transport: rt}}
		c.Logger = slog.New(slog.NewTextHandler(logs, nil))
	})
	h.send("alice", map[string]any{"taskPushNotificationConfig": map[string]any{"url": "http://127.0.0.1:9/hook"}})
	for deadline := time.Now().Add(3 * time.Second); rt.calls.Load() == 0 || len(h.srv.push.sem) != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("calls=%d sem=%d", rt.calls.Load(), len(h.srv.push.sem))
		}
	}
	if !strings.Contains(logs.String(), "push delivery panicked") {
		t.Errorf("missing push panic log: %s", logs.String())
	}
	if task := h.send("alice"); task.Status.State != TaskStateCompleted {
		t.Fatalf("post-panic=%s", task.Status.State)
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
