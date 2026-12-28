package chat_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/chat"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func setup(t *testing.T) (*live.Live, *protocol.Tools) {
	t.Helper()
	d, cleanup, err := db.EphemeralSQLite("kiln-chat")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	l, err := live.New(journal.NewMemory(), factory)
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	srv := chat.New(l, tools)
	srv.Mount(l.Aux())
	l.SetFallbackHTML(chat.HostHTML())
	return l, tools
}

func TestHostFallbackOnUnmappedHTMLPath(t *testing.T) {
	l, _ := setup(t)
	for _, path := range []string{"/", "/anything", "/random/junk"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{"Kiln", "/__gofastr/runtime.js"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s body missing %q: %s", path, want, body)
			}
		}
	}
}

func TestNonHTMLPathStill404s(t *testing.T) {
	l, _ := setup(t)
	req := httptest.NewRequest(http.MethodGet, "/some/api/endpoint", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404 for JSON request, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestWidgetCSSServed(t *testing.T) {
	l, _ := setup(t)
	req := httptest.NewRequest(http.MethodGet, "/kiln/chat/widget.css", nil)
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{".kiln-widget", ".kiln-panel", "backdrop-filter", ".kiln-corner-bottom-right"} {
		if !strings.Contains(body, want) {
			t.Errorf("widget.css missing %q", want)
		}
	}
}

func TestWorldEndpointReturnsJSON(t *testing.T) {
	l, tools := setup(t)
	tools.AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	})
	req := httptest.NewRequest(http.MethodGet, "/kiln/world", nil)
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, rec.Body.String())
	}
	w, ok := got["world"].(map[string]any)
	if !ok {
		t.Fatalf("missing world: %v", got)
	}
	ents, _ := w["entities"].(map[string]any)
	if _, hit := ents["posts"]; !hit {
		t.Errorf("posts missing: %v", w)
	}
}

func TestStatusEndpointDefaults(t *testing.T) {
	l, tools := setup(t)
	tools.AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	})
	tools.Chat(t.Context(), protocol.ChatArgs{Role: "user", Text: "hi"})
	tools.Chat(t.Context(), protocol.ChatArgs{Role: "assistant", Text: "hello!"})
	tools.ProposePlan(t.Context(), protocol.ProposePlanArgs{
		PlanID: "p-pending", Steps: []string{"think"},
	})

	req := httptest.NewRequest(http.MethodGet, "/kiln/status", nil)
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, rec.Body.String())
	}

	// Defaults: counts, last_user, last_assistant, pending_plans, recent.
	for _, want := range []string{"counts", "last_user", "last_assistant", "pending_plans", "recent"} {
		if _, ok := got[want]; !ok {
			t.Errorf("default response missing %q: %v", want, got)
		}
	}
	// Default does NOT include heavy fields.
	for _, unwanted := range []string{"world", "plans", "chat"} {
		if _, ok := got[unwanted]; ok {
			t.Errorf("default response should not include %q (caller didn't ask): %v", unwanted, got)
		}
	}

	// counts shape sanity.
	counts, _ := got["counts"].(map[string]any)
	if counts["entities"].(float64) != 1 {
		t.Errorf("entities count = %v, want 1", counts["entities"])
	}
	if counts["plans"].(float64) != 1 {
		t.Errorf("plans count = %v, want 1", counts["plans"])
	}
	if counts["chat"].(float64) != 2 {
		t.Errorf("chat count = %v, want 2", counts["chat"])
	}

	// last_user / last_assistant shape sanity.
	lu, _ := got["last_user"].(map[string]any)
	if lu == nil || lu["message"] == nil {
		t.Errorf("last_user missing or empty: %v", got["last_user"])
	}
	la, _ := got["last_assistant"].(map[string]any)
	if la == nil || la["message"] == nil {
		t.Errorf("last_assistant missing: %v", got["last_assistant"])
	}

	// pending_plans contains the un-decided one.
	pending, _ := got["pending_plans"].([]any)
	if len(pending) != 1 {
		t.Errorf("pending_plans count = %d, want 1", len(pending))
	}
}

func TestStatusEndpointFieldsParam(t *testing.T) {
	l, tools := setup(t)
	tools.AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	})

	// Only counts.
	req := httptest.NewRequest(http.MethodGet, "/kiln/status?fields=counts", nil)
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if _, ok := got["counts"]; !ok {
		t.Errorf("counts missing under fields=counts: %v", got)
	}
	if _, ok := got["recent"]; ok {
		t.Errorf("recent should not appear when not requested: %v", got)
	}
	if _, ok := got["last_user"]; ok {
		t.Errorf("last_user should not appear when not requested: %v", got)
	}

	// world only, heavy field, opt-in.
	req = httptest.NewRequest(http.MethodGet, "/kiln/status?fields=world", nil)
	rec = httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	got = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	w, ok := got["world"].(map[string]any)
	if !ok {
		t.Fatalf("world missing under fields=world: %v", got)
	}
	if _, hit := w["entities"].(map[string]any); !hit {
		t.Errorf("world.entities missing: %v", w)
	}
}

func TestStatusEndpointRecentN(t *testing.T) {
	l, tools := setup(t)
	for range 25 {
		tools.Chat(t.Context(), protocol.ChatArgs{Role: "user", Text: "msg"})
	}

	req := httptest.NewRequest(http.MethodGet, "/kiln/status?fields=recent&recent_n=5", nil)
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	recent, _ := got["recent"].([]any)
	if len(recent) != 5 {
		t.Errorf("recent length = %d, want 5", len(recent))
	}
}

func TestToolDispatchHappyPath(t *testing.T) {
	l, _ := setup(t)
	body := bytes.NewBufferString(`{"entity":{"name":"posts","fields":[{"name":"title","type":"string"}]}}`)
	req := httptest.NewRequest(http.MethodPost, "/kiln/tool/add_entity", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var res protocol.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !res.OK {
		t.Errorf("expected OK, got %+v", res)
	}
}

func postToolRaw(t *testing.T, l http.Handler, path, raw string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	return rec
}

func TestToolDispatchUnknownTool(t *testing.T) {
	l, _ := setup(t)
	if rec := postToolRaw(t, l, "/kiln/tool/not_real", `{}`); rec.Code == http.StatusOK {
		t.Errorf("expected non-200 for unknown tool, got %d", rec.Code)
	}
}

// Every descriptor must be reachable via the HTTP /kiln/tool/{name}
// surface. The two dispatch tables (kiln/agent/loop.go for in-process
// + MCP, kiln/chat/server.go for HTTP) are easy to update out of step
// This test pins the invariant: if you add a descriptor, you also
// have to wire HTTP, otherwise the tool surface published in /kiln/world
// claims a tool that callers can't actually invoke from curl.
func TestEveryDescriptorReachableViaHTTP(t *testing.T) {
	l, tools := setup(t)
	for _, d := range tools.List() {
		t.Run(d.Name, func(t *testing.T) {
			// Send `{}`, most tools fail validation, which is fine. We
			// only care that the dispatcher recognized the tool name
			// and got far enough to invoke it. Status 400 with body
			// "unknown tool" is the failure mode this guards against.
			rec := postToolRaw(t, l, "/kiln/tool/"+d.Name, `{}`)
			if strings.Contains(rec.Body.String(), "unknown tool") {
				t.Fatalf("HTTP dispatcher reports %q as unknown — wire it in kiln/chat/server.go's tool switch (it's in the descriptor table but not the HTTP path)", d.Name)
			}
		})
	}
}

func TestToolDispatchInvalidJSON(t *testing.T) {
	l, _ := setup(t)
	if rec := postToolRaw(t, l, "/kiln/tool/add_entity", `not json`); rec.Code == http.StatusOK {
		t.Errorf("invalid JSON should fail, got %d", rec.Code)
	}
}

func TestChatMessageEndpoint(t *testing.T) {
	l, _ := setup(t)
	body := bytes.NewBufferString(`{"role":"user","text":"hello"}`)
	req := httptest.NewRequest(http.MethodPost, "/kiln/chat/message", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestChatPanelSurvivesRebuild(t *testing.T) {
	l, tools := setup(t)
	// Trigger a rebuild via a world edit.
	tools.AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "x", Fields: []world.Field{{Name: "y", Type: "string"}}},
	})
	// Panel assets and host fallback should still respond.
	for _, path := range []string{"/kiln/chat/widget.css"} {
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("after rebuild, %s = %d", path, rec.Code)
		}
	}
	// Host fallback still serves on unmapped HTML paths.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("after rebuild, / fallback = %d", rec.Code)
	}
}

func TestSSEMountedOnAux(t *testing.T) {
	// SSE handler must be reachable via aux router so it survives rebuilds.
	// Run against a real httptest.Server so the connection can be closed.
	l, _ := setup(t)
	srv := httptest.NewServer(l)
	defer srv.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/.kiln/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		t.Errorf(".kiln/events should be mounted on aux, got 404")
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", ct)
	}
	cancel() // close the stream
}

// TestWorldDumpRedactsSecrets pins that the browsable world IR does not
// serve credentials.
//
// /kiln/world marshals sess.World wholesale, and the world carries
// App.Auth.JWTSecret and App.Admin.SeedPassword. The chat panel links
// the endpoint from every page, so a session-forging secret and an
// admin password sat one click away in a tab, the same class as the
// v0.11.0 secrets-to-env fix, on a sibling that was missed.
func TestWorldDumpRedactsSecrets(t *testing.T) {
	l, tools := setup(t)
	tools.AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	})
	// Set the credential-bearing config directly on the live world,
	// this is the state a `kiln` session reaches after configuring auth.
	l.ReadSession(func(sess *journal.Session) {
		sess.World.App.Auth.Enabled = true
		sess.World.App.Auth.JWTSecret = "SUPER-SECRET-JWT-VALUE" // nosecret: test fixture
		sess.World.App.Admin.Enabled = true
		sess.World.App.Admin.SeedEmail = "admin@example.com"
		sess.World.App.Admin.SeedPassword = "SUPER-SECRET-ADMIN-PW" // nosecret: test fixture
	})

	req := httptest.NewRequest(http.MethodGet, "/kiln/world", nil)
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, secret := range []string{"SUPER-SECRET-JWT-VALUE", "SUPER-SECRET-ADMIN-PW"} {
		if strings.Contains(body, secret) {
			t.Errorf("SECURITY: [disclosure] /kiln/world served %s verbatim", secret)
		}
	}
	// Non-secret configuration must survive, a redaction that blanks
	// the whole section makes the endpoint useless for its actual job.
	if !strings.Contains(body, "admin@example.com") {
		t.Errorf("redaction removed non-secret config too: %s", body)
	}
}

// A tool call carrying an integer past 2^53 keeps the digits the agent
// sent: in the tool_call envelope, every world_edit payload, and the live
// world /kiln/world serves (seed rows reach the database from it).
// json.Unmarshal into an `any` slot rounded 9007199254740993 to
// 9007199254740992 at each.
func TestToolJournalKeepsBigIntegers(t *testing.T) {
	const exact, rounded = "9007199254740993", "9007199254740992"
	d, cleanup, err := db.EphemeralSQLite("kiln-chat-bigint")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	j := journal.NewMemory()
	l, err := live.New(j, func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	chat.New(l, tools).Mount(l.Aux())

	post := func(tool, body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/kiln/tool/"+tool, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, req)
		var res protocol.Result
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || !res.OK {
			t.Fatalf("%s: %d %s", tool, rec.Code, rec.Body.String())
		}
	}
	post("add_entity", `{"entity":{"name":"items","fields":[{"name":"n","type":"int"}],"properties":{"big":`+exact+`}}}`)
	post("add_field", `{"entity":"items","field":{"name":"m","type":"int","default":`+exact+`}}`)
	if res := tools.ProposePlan(t.Context(), protocol.ProposePlanArgs{
		PlanID: "p1", Steps: []string{"update items"},
		Targets: []journal.PlanTarget{{Op: "update_entity", Name: "items"}},
	}); !res.OK {
		t.Fatalf("propose: %+v", res)
	}
	if res := tools.ApprovePlan(t.Context(), protocol.ApprovePlanArgs{PlanID: "p1"}); !res.OK {
		t.Fatalf("approve: %+v", res)
	}
	post("update_entity", `{"plan_id":"p1","entity":{"name":"items","fields":[{"name":"n","type":"int"},{"name":"m","type":"int"}],"properties":{"big":`+exact+`}}}`)
	post("add_page", `{"page":{"path":"/big","tree":{"kind":"div","_id":"root","props":{"n":`+exact+`}}}}`)
	post("update_page_element", `{"path":"/big","element_id":"root","patch":{"op":"set_props","set_props":{"n":`+exact+`}}}`)
	post("add_hook", `{"hook":{"id":"h1","entity":"items","when":"before_create","action":{"kind":"set_field","params":{"field":"n","value":`+exact+`}}}}`)
	post("add_route", `{"route":{"method":"GET","path":"/big","action":{"kind":"respond_json","params":{"status":200,"body":{"n":`+exact+`}}}}}`)
	post("add_seed", `{"seed":{"entity":"items","rows":[{"n":`+exact+`}]}}`)

	entries, err := j.Read()
	if err != nil {
		t.Fatal(err)
	}
	edits := map[journal.Op]bool{}
	for _, e := range entries {
		if e.Kind != journal.KindToolCall && e.Kind != journal.KindWorldEdit {
			continue
		}
		// An update's "prev" is the live world's snapshot: it holds the
		// digits only if the world was rebuilt from the journal exactly.
		if strings.Contains(string(e.Payload), rounded) || !strings.Contains(string(e.Payload), exact) {
			t.Errorf("%s %s journaled %s, want %s", e.Kind, e.Op, e.Payload, exact)
		}
		if e.Kind == journal.KindWorldEdit {
			edits[e.Op] = true
		}
	}
	if len(edits) != 8 {
		t.Errorf("world edits journaled = %v, want all 8 tools", edits)
	}

	req := httptest.NewRequest(http.MethodGet, "/kiln/world", nil)
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if body := rec.Body.String(); strings.Contains(body, rounded) || !strings.Contains(body, exact) {
		t.Errorf("/kiln/world shows %s, want %s: %.600s", rounded, exact, body)
	}
}

// Over HTTP an empty body is world_get's zero args, while every other
// args-taking tool refuses it; undo and reset_session never read the body.
func TestDispatchEmptyBody(t *testing.T) {
	l, _ := setup(t)
	if res := toolPost(t, l, "world_get", ""); !res.OK {
		t.Errorf("world_get with an empty body: %+v", res)
	}
	if res := toolPost(t, l, "undo", "not json"); res.Error != "nothing to undo" {
		t.Errorf("undo read its body: %+v", res)
	}
}

// toolPost drives POST /kiln/tool/<name> the way the agent's $KILN_URL
// client does, and decodes the Result.
func toolPost(t *testing.T, l *live.Live, name, body string) protocol.Result {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/kiln/tool/"+name, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /kiln/tool/%s: status %d body %s", name, rec.Code, rec.Body.String())
	}
	var res protocol.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("POST /kiln/tool/%s: decode %v: %s", name, err, rec.Body.String())
	}
	return res
}

// The HTTP tool API wraps every journaled tool in a tool_call and a
// tool_result envelope, so one add_entity writes three journal entries.
// Undo used to truncate exactly one: it removed the tool_result, left
// the entity in the world, and re-derived the DB anyway, so the edit
// stayed and the rows went. Undo reverts the most recent world edit.
func TestHTTPUndoRevertsEnvelopedEdit(t *testing.T) {
	l, _ := setup(t)
	if res := toolPost(t, l, "add_entity", `{"entity":{"name":"posts","fields":[{"name":"title","type":"string"}]}}`); !res.OK {
		t.Fatalf("add_entity: %+v", res)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/posts", strings.NewReader(`{"title":"hello"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code/100 != 2 {
		t.Fatalf("POST /api/posts: status %d body %s", rec.Code, rec.Body.String())
	}

	if res := toolPost(t, l, "undo", `{}`); !res.OK {
		t.Fatalf("undo: %+v", res)
	}
	l.ReadSession(func(sess *journal.Session) {
		if _, ok := sess.World.Entities["posts"]; ok {
			t.Errorf("undo left entity posts in the world: it truncated an envelope, not the edit")
		}
	})
	entries, err := l.Journal().Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("undo left journal entry kind=%s op=%s (want an empty journal)", e.Kind, e.Op)
	}
}

// world_get hands the world to the caller over the HTTP tool API, MCP,
// and ACP. GET /kiln/world and /kiln/status redact the credentials it
// carries; world_get returned them verbatim, so the same jwt_secret,
// seed_password and credentialed db_url were one tool call away. The
// in-process world keeps the real values: freeze reads those.
func assertWorldGetRedacted(t *testing.T, l *live.Live, path string, canaries []string) {
	t.Helper()
	res := toolPost(t, l, "world_get", path)
	if !res.OK {
		t.Fatalf("world_get %s: %+v", path, res)
	}
	body, err := json.Marshal(res.Result)
	if err != nil {
		t.Fatal(err)
	}
	for _, canary := range canaries {
		if strings.Contains(string(body), canary) {
			t.Errorf("SECURITY: world_get %s returned %q verbatim: %.400s", path, canary, body)
		}
	}
	if !strings.Contains(string(body), "root@example.test") {
		t.Errorf("redaction removed non-secret config too: %.400s", body)
	}
}

func TestWorldGetRedactsSecrets(t *testing.T) {
	l, _ := setup(t)
	const (
		jwt  = "jwt-canary-0123456789"             // nosecret: test fixture
		seed = "seed-canary-0123456789"            // nosecret: test fixture
		dsn  = "postgres://app:dsn-canary-0123@db" // nosecret: test fixture
	)
	if res := toolPost(t, l, "set_app_config", `{"config":{"name":"sec","db_url":"`+dsn+`",`+
		`"auth":{"enabled":true,"dev_mode":true,"jwt_secret":"`+jwt+`"},`+
		`"admin":{"enabled":true,"seed_email":"root@example.test","seed_password":"`+seed+`"}}}`); !res.OK {
		t.Fatalf("set_app_config: %+v", res)
	}
	for _, path := range []string{`{}`, `{"path":""}`} {
		assertWorldGetRedacted(t, l, path, []string{jwt, seed, "dsn-canary-0123"})
	}
	l.ReadSession(func(sess *journal.Session) {
		app := sess.World.App
		if app.Auth.JWTSecret != jwt || app.Admin.SeedPassword != seed || app.DBURL != dsn {
			t.Errorf("redaction reached the in-process world: %+v", app)
		}
	})
}
