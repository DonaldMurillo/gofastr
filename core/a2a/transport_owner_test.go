package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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
	_ = st.CreateTask(ctx, inA)
	_ = st.CreateTask(ctx, inB)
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
