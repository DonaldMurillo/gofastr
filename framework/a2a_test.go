//gofastr:test-reads /gofastr.settings.yml
package framework

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/ownertest"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func a2aNotesConfig() entity.EntityConfig {
	crudTrue := true
	return entity.EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{CRUD: &crudTrue, MCP: true},
	}.WithTimestamps(false)
}

func a2aEchoPayload(text string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m1","role":"ROLE_USER","metadata":{"skill":"echo"},"parts":[{"text":%q}]}}}`, text)
}

func postA2A(t *testing.T, addr, bearer, payload string, hdrs ...[2]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/a2a", strings.NewReader(payload))
	mustf(t, err, "build request")
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for _, h := range hdrs {
		req.Header.Set(h[0], h[1])
	}
	resp, err := http.DefaultClient.Do(req)
	mustf(t, err, "POST /a2a")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func wantA2ATaskState(t *testing.T, code int, body []byte, wantState string) map[string]any {
	t.Helper()
	wantEq(t, code, http.StatusOK, string(body))
	task := a2aTask(t, body)
	wantEq(t, taskState(task), wantState, string(body))
	return task
}

func TestA2ACardKeepsSkillModes(t *testing.T) {
	app := NewApp(WithDB(sqliteDB(t)), WithA2A(A2AConfig{}))
	app.Entity("notes", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}, Exposure: &entity.ExposureConfig{MCP: true}}.WithTimestamps(false))
	host := uihost.New(uiapp.NewApp("cards"), uihost.WithAgentCard(uihost.AgentCardConfig{Name: "Cards", A2AEndpoint: "/a2a", Skills: app.A2ASkills()}))
	response := serveReq(t, host, "GET", "/.well-known/agent-card.json", nil)
	card := decodeJSON[struct {
		Skills []struct {
			ID          string
			InputModes  []string `json:"inputModes"`
			OutputModes []string `json:"outputModes"`
		}
	}](t, response)
	for _, skill := range card.Skills {
		if skill.ID == "entity.notes" {
			checkFalsef(t, !slices.Equal(skill.InputModes, []string{"application/json"}) || !slices.Equal(skill.OutputModes, []string{"application/json"}), "entity card modes: input=%v output=%v", skill.InputModes, skill.OutputModes)
			return
		}
	}
	t.Fatalf("entity skill missing: %s", response.Body.String())
}

func TestA2A_PathMustStartWithSlash(t *testing.T) {
	mustPanicContains(t, "must start with /", func() { NewApp(WithA2A(A2AConfig{Path: "a2a"})) })
}

func TestA2A_AccessorNilUntilStarted(t *testing.T) {
	installA2AOwnerExtractor(t)
	app := NewApp(WithA2A(A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}}))
	wantTrue(t, app.A2A() == nil, "A2A() must be nil before Start mounts the exchange")
	wantFalse(t, NewApp().A2A() != nil || NewApp().A2ASkills() != nil, "an app without WithA2A must report no exchange and no skills")
	startOnRandomPort(t, app)
	wantFalse(t, app.A2A() == nil, "A2A() must be the mounted server after Start")
	got := app.A2A().Skills()
	wantFalsef(t, len(got) != 1 || got[0].ID != "echo", "skills = %+v, want echo only", got)
}

func TestA2A_NoSkillsAtAllFailsMount(t *testing.T) {
	installA2AOwnerExtractor(t)
	app := NewApp(WithA2A(A2AConfig{DisableEntitySkills: true}))
	wantErrContains(t, app.mountA2A(), "at least one skill")
}

func TestA2A_EntitySkillGroupingIgnoresCustomTools(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}})
	noop := func(context.Context, map[string]any) (any, error) { return nil, nil }
	for _, name := range []string{"report_create", "notes_purge", "audit.export", "v2.notes.list", "v2.ghost.get"} {
		mustf(t, env.app.MCP.RegisterTool(name, name, map[string]any{"type": "object"}, noop), "register %s", name)
	}
	sets := env.app.entitySkillSetsFrom(env.app.MCP.ListTools())
	var keys []string
	for _, s := range sets {
		key := s.entity
		if s.ns != "" {
			key = s.ns + "." + s.entity
		}
		keys = append(keys, key)
	}
	wantEq(t, strings.Join(keys, ","), "notes,v2.notes")
	v2 := env.app.newEntitySkill(sets[1])
	wantFalsef(t, v2.ID != "entity.v2.notes" || v2.Tags[1] != "v2.notes", "namespaced skill = %+v", v2)
	wantContains(t, v2.Description, "\nlist()")
}

func TestCapitalizeEdges(t *testing.T) {
	for in, want := range map[string]string{"": "", "Notes": "Notes", "notes": "Notes", "1x": "1x"} {
		checkEq(t, capitalize(in), want, in)
	}
}

func TestEntityInvocationRefusals(t *testing.T) {
	txt := "list please"
	num := any(3.0)
	noOp := any(map[string]any{"skill": "entity.notes"})
	badArgs := any(map[string]any{"operation": "list", "arguments": "nope"})
	nilArgs := any(map[string]any{"operation": "get", "arguments": nil})
	for name, msg := range map[string]*a2a.Message{
		"nil message": nil, "text only": {Parts: []a2a.Part{{Text: &txt}}},
		"non-object data": {Parts: []a2a.Part{{Data: &num}}}, "no operation": {Parts: []a2a.Part{{Data: &noOp}}},
	} {
		checkErrf(t, err3(entityInvocation(msg)), "%s: accepted", name)
	}
	checkErrContains(t, err3(entityInvocation(&a2a.Message{Parts: []a2a.Part{{Data: &badArgs}}})), "must be an object")
	op, args, err := entityInvocation(&a2a.Message{Parts: []a2a.Part{{Data: &nilArgs}}})
	checkFalsef(t, err != nil || op != "get" || args == nil || len(args) != 0, "nil arguments: op=%q args=%v err=%v", op, args, err)
}

// TestEntityInvocationMissingOperationFallsThrough pins the data-part
// loop's presence-before-type contract: a part whose object simply
// LACKS "operation" (e.g. a routing hint) is skipped, not rejected, so
// a valid operation in a LATER part still parses.
func TestEntityInvocationMissingOperationFallsThrough(t *testing.T) {
	hint, valid := any(map[string]any{"skill": "entity.notes"}), any(map[string]any{"operation": "list"})
	op, args, err := entityInvocation(&a2a.Message{Parts: []a2a.Part{{Data: &hint}, {Data: &valid}}})
	mustf(t, err, "missing key before a later valid part must fall through")
	wantFalsef(t, op != "list" || args == nil || len(args) != 0, "op=%q args=%v", op, args)
}

// TestEntityInvocationPresentNonStringRejected: a PRESENT non-string
// "operation" is a client error, not a skip — the empty-string skip
// and the missing-key skip must not swallow it.
func TestEntityInvocationPresentNonStringRejected(t *testing.T) {
	badOp, nilOp := any(map[string]any{"operation": any(3.0)}), any(map[string]any{"operation": nil})
	wantErrContains(t, err3(entityInvocation(&a2a.Message{Parts: []a2a.Part{{Data: &badOp}}})), `data part "operation" must be a string`)
	wantErr(t, err3(entityInvocation(&a2a.Message{Parts: []a2a.Part{{Data: &nilOp}}})), "nil-valued operation must be rejected, not skipped")
}

// A tool refusal (update without an id) fails the task and carries the
// refusal text; it is not a rejection, which is reserved for a request
// the skill cannot even read.
func TestA2A_ToolErrorFailsTask(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}})
	code, body := env.a2aRequest(t, "tok-alice", a2aSendMessage("update", map[string]any{}))
	wantA2ATaskState(t, code, body, string(a2a.TaskStateFailed))
}

// Property: a delegated embed grant minted for a third-party framed UI surface
// is refused 403 with Cache-Control no-store on POST /a2a before any skill,
// entity tool, task store call or extended card callback runs, matching /mcp
// and /.debug/*.
func TestA2ARefusesEmbedGrant(t *testing.T) {
	installA2AOwnerExtractor(t)
	var skillRan, cardRan atomic.Bool
	r := router.New()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := req.Context()
			switch req.Header.Get("Authorization") {
			case "Bearer embed-alice":
				ctx = fembed.WithGrant(handler.SetUser(ctx, &a2aTestUser{id: "u-alice"}), fembed.Grant{Surface: "widget", Subject: "u-alice", Scopes: []string{"notes:read"}})
			case "Bearer session-alice":
				ctx = handler.SetUser(ctx, &a2aTestUser{id: "u-alice"})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	app := NewApp(
		WithDB(sqliteDB(t)), WithoutDefaultMiddleware(), WithRouter(r),
		WithA2A(A2AConfig{
			Skills: []a2a.Skill{{
				ID: "echo", Name: "Echo", Description: "echo",
				Handler: func(_ context.Context, tc a2a.TaskContext) error {
					skillRan.Store(true)
					return tc.Complete(a2a.TextPart("secret"))
				},
			}},
			ExtendedCard: func(context.Context, string) (map[string]any, error) {
				cardRan.Store(true)
				return map[string]any{"name": "extended"}, nil
			},
		}),
	)
	app.Entity("notes", a2aNotesConfig())
	addr, _ := startOnRandomPort(t, app)
	for _, s := range []struct{ name, payload string }{
		{"hand-written skill", a2aEchoPayload("hi")},
		{"entity skill", a2aSendMessage("list", map[string]any{})},
		{"extended card", `{"jsonrpc":"2.0","id":2,"method":"GetExtendedAgentCard","params":{}}`},
		{"list tasks", `{"jsonrpc":"2.0","id":3,"method":"ListTasks","params":{}}`},
	} {
		t.Run("embed/"+s.name, func(t *testing.T) {
			resp, body := postA2A(t, addr, "embed-alice", s.payload)
			checkEq(t, resp.StatusCode, http.StatusForbidden, s.name+": "+string(body))
			checkContains(t, resp.Header.Get("Cache-Control"), "no-store", s.name)
		})
	}
	checkFalsef(t, skillRan.Load() || cardRan.Load(), "SECURITY: [audience-embed] embed grant reached handlers (skillRan=%v cardRan=%v)", skillRan.Load(), cardRan.Load())
	resp, body := postA2A(t, addr, "session-alice", a2aEchoPayload("hi"))
	wantFalsef(t, resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "TASK_STATE_COMPLETED"), "control session caller failed: %d %s", resp.StatusCode, body)
}

// Property: a derived entity.* A2A skill checks ListToolsFor before reporting
// available operations, so a caller refused by WithMCPGate never sees the
// entity's operation list, and operations hidden by SetCallGate or a per-tool
// gate never appear in rejection messages.
func TestA2AGatedSkillHidesOperations(t *testing.T) {
	t.Run("server MCP gate hides operations on bad or missing op", testA2AServerMCPGateHidesOps)
	t.Run("call gate hides disabled operation from error list", testA2ACallGateHidesOps)
	t.Run("per-tool gate hides forbidden operation from error list", testA2AToolGateHidesOps)
}

func testA2AServerMCPGateHidesOps(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}}, WithMCPGate(a2aAdminOnlyGate))
	for _, tc := range []struct{ name, payload string }{
		{"unknown operation", a2aSendMessage("bogus", map[string]any{})},
		{"missing operation", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"role":"ROLE_USER","metadata":{"skill":"entity.notes"},"parts":[{"text":"hi"}]}}}`},
	} {
		code, body := env.a2aRequest(t, "tok-alice", tc.payload)
		wantEq(t, code, http.StatusOK, tc.name)
		s := string(body)
		checkNotContains(t, s, "operations:", tc.name)
		checkNotContains(t, s, "delete", tc.name)
		checkContains(t, s, "mcp is admin-only", tc.name)
	}
}

func testA2ACallGateHidesOps(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}})
	env.app.MCP.SetCallGate(func(name string) error {
		if name == "notes_delete" {
			return errors.New("module disabled")
		}
		return nil
	})
	t.Cleanup(func() { env.app.MCP.SetCallGate(nil) })
	_, body := env.a2aRequest(t, "tok-alice", a2aSendMessage("bogus", map[string]any{}))
	checkNotContains(t, string(body), "delete")
	checkContains(t, string(body), "list")
}

func testA2AToolGateHidesOps(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}})
	env.app.MCP.UnregisterTool("notes_delete")
	must(t, env.app.MCP.RegisterTool("notes_delete", "delete note", map[string]any{"type": "object"},
		func(context.Context, map[string]any) (any, error) { return nil, nil }, mcp.WithToolGate(a2aAdminOnlyGate)))
	_, body := env.a2aRequest(t, "tok-alice", a2aSendMessage("bogus", map[string]any{}))
	checkNotContains(t, string(body), "delete")
	_, bobBody := env.a2aRequest(t, "tok-bob", a2aSendMessage("bogus", map[string]any{}))
	checkContains(t, string(bobBody), "delete")
}

// a2aAdminOnlyGate is a WithMCPGate precondition that admits only u-bob,
// the shape of an admin-only /mcp.
func a2aAdminOnlyGate(ctx context.Context) error {
	if raw, ok := handler.GetUser(ctx); ok {
		if u, ok := raw.(*a2aTestUser); ok && u.id == "u-bob" {
			return nil
		}
	}
	return errors.New("mcp is admin-only")
}

// The agent card is public, and its entity skills name every entity and
// its field names. The card lists what an anonymous tools/list would show.
func TestA2ACardHidesGatedEntitySkills(t *testing.T) {
	skillIDs := func(gate func(context.Context) error) []string {
		installA2AOwnerExtractor(t)
		app := NewApp(WithDB(sqliteDB(t)), WithA2A(A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}}), WithMCPGate(gate))
		app.Entity("notes", a2aNotesConfig())
		var ids []string
		for _, sk := range app.A2ASkills() {
			ids = append(ids, sk.ID)
		}
		return ids
	}
	checkTrue(t, slices.Equal(skillIDs(MCPRequireUser()), []string{"echo"}), "SECURITY: [disclosure] gated card skills leaked")
	checkTrue(t, slices.Equal(skillIDs(func(context.Context) error { return nil }), []string{"echo", "entity.notes"}), "open gate card skills mismatch")
}

// The entity skills call the MCP tools in process, and Server.CallTool
// skips the server-wide gate: a host that closed /mcp to everyone but its
// admin still served every entity's CRUD at POST /a2a to any signed-in caller.
func TestA2ASkillHonorsMCPGate(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}}, WithMCPGate(a2aAdminOnlyGate))
	env.seedNote(t, "n1", "u-alice", "alice only")
	env.seedNote(t, "n2", "u-bob", "bob only")
	code, body := env.a2aRequest(t, "tok-alice", a2aSendMessage("list", map[string]any{}))
	wantEq(t, code, http.StatusOK, string(body))
	task := a2aTask(t, body)
	wantFalsef(t, taskState(task) == "TASK_STATE_COMPLETED" || strings.Contains(string(body), "alice only"), "SECURITY: [authz] MCP gate refused alice but A2A ran: %s", body)
	checkContains(t, string(body), "mcp is admin-only")
	code, body = env.a2aRequest(t, "tok-bob", a2aSendMessage("list", map[string]any{}))
	task = wantA2ATaskState(t, code, body, "TASK_STATE_COMPLETED")
	wantTruef(t, slices.Contains(artifactTitles(t, task), "bob only"), "bob's row missing: %s", body)
}

// Property: a browser Origin naming an authority other than the
// request's Host is refused before dispatch unless the host listed it.
func TestA2AAllowedOriginsPassthrough(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}, AllowedOrigins: []string{"https://tunnel.example"}})
	post := func(origin string) int {
		resp, _ := postA2A(t, env.addr, "tok-alice", a2aEchoPayload("hi"), [2]string{"Origin", origin})
		return resp.StatusCode
	}
	wantEq(t, post("https://tunnel.example"), http.StatusOK)
	wantEq(t, post("https://evil.example"), http.StatusForbidden)
}

// TestA2A_ShutdownEndsDetachedRuns: a returnImmediately run outlives its
// request, so App.Shutdown is the only thing that can stop it. Shutdown
// cancels the run and does not return before the handler has.
func TestA2A_ShutdownEndsDetachedRuns(t *testing.T) {
	started, returned := make(chan struct{}), make(chan struct{})
	hold := a2a.Skill{
		ID: "hold", Name: "Hold", Description: "Runs until cancelled.",
		Handler: func(ctx context.Context, _ a2a.TaskContext) error {
			close(started)
			<-ctx.Done()
			close(returned)
			return ctx.Err()
		},
	}
	e := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{hold}, DisableEntitySkills: true})
	code, body := e.a2aRequest(t, "tok-alice", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{"text":"go"}],"metadata":{"skill":"hold"}},"configuration":{"returnImmediately":true}}}`)
	wantEq(t, code, http.StatusOK, string(body))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("the skill never started: %s", body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = e.app.Shutdown(ctx)
	select {
	case <-returned:
	default:
		t.Fatal("App.Shutdown returned while the A2A run was still running")
	}
}

// WithA2A passes the scopes the token holds (access.HeldScopes) to the
// server, which records them on each task.
func TestA2ANarrowTokenCannotListSessionTasks(t *testing.T) {
	installA2AOwnerExtractor(t)
	r := router.New()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := req.Context()
			switch req.Header.Get("Authorization") {
			case "Bearer session-alice":
				ctx = handler.SetUser(ctx, &a2aTestUser{id: "u-alice"})
			case "Bearer token-alice":
				ctx = access.WithHeldScopes(handler.SetUser(ctx, &a2aTestUser{id: "u-alice"}), []string{"customers:read"})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	app := NewApp(WithDB(sqliteDB(t)), WithoutDefaultMiddleware(), WithRouter(r), WithA2A(A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}}))
	addr, _ := startOnRandomPort(t, app)
	env := &a2aTestEnv{app: app, addr: addr}
	code, body := env.a2aRequest(t, "session-alice", a2aEchoPayload("session secret"))
	wantEq(t, code, http.StatusOK, string(body))
	wantContains(t, string(body), "TASK_STATE_COMPLETED")
	list := `{"jsonrpc":"2.0","id":2,"method":"ListTasks","params":{"includeArtifacts":true}}`
	_, body = env.a2aRequest(t, "token-alice", list)
	checkNotContains(t, string(body), "session secret")
	_, body = env.a2aRequest(t, "session-alice", list)
	checkContains(t, string(body), "session secret")
}

// WithA2A passes the resolved tenant to the server, which records it on each task.
func TestA2ATaskStaysInItsTenant(t *testing.T) {
	installA2AOwnerExtractor(t)
	r := router.New()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := handler.SetUser(req.Context(), &a2aTestUser{id: "u-alice"})
			if id := req.Header.Get("X-Test-Active-Tenant"); id != "" {
				ctx = tenant.SetTenantID(ctx, id)
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	app := NewApp(WithDB(sqliteDB(t)), WithoutDefaultMiddleware(), WithRouter(r), WithA2A(A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}}))
	addr, _ := startOnRandomPort(t, app)
	call := func(tenantID, payload string) string {
		_, body := postA2A(t, addr, "session-alice", payload, [2]string{"X-Test-Active-Tenant", tenantID})
		return string(body)
	}
	wantContains(t, call("A", a2aEchoPayload("tenant A secret")), "TASK_STATE_COMPLETED")
	list := `{"jsonrpc":"2.0","id":2,"method":"ListTasks","params":{"includeArtifacts":true}}`
	checkNotContains(t, call("B", list), "tenant A secret")
	checkContains(t, call("A", list), "tenant A secret")
}

// a2aTestUser is the minimal auth.User the owner extractor reads.
type a2aTestUser struct{ id string }

func (u *a2aTestUser) GetID() string { return u.id }

var a2aTestTokens = map[string]string{"tok-alice": "u-alice", "tok-bob": "u-bob"}

// a2aBearerAuth resolves the caller from an Authorization: Bearer header
// the way battery/auth's middlewares do: identity comes from the
// transport, and a request with no resolvable credential is ANONYMOUS.
func a2aBearerAuth(tokens map[string]string) router.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var user any
			if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
				if id, ok := tokens[tok]; ok {
					user = &a2aTestUser{id: id}
				}
			}
			next.ServeHTTP(w, r.WithContext(handler.SetUser(r.Context(), user)))
		})
	}
}

var installA2AOwnerExtractor = ownertest.Install[*a2aTestUser]

// a2aEchoSkill is a hand-written skill: echoes text parts into one
// artifact and completes.
func a2aEchoSkill() a2a.Skill {
	return a2a.Skill{
		ID: "echo", Name: "Echo", Description: "Echoes the message's text parts into one artifact.", Tags: []string{"test"},
		Handler: func(ctx context.Context, t a2a.TaskContext) error {
			if err := t.Working(); err != nil {
				return err
			}
			var texts []string
			for _, p := range t.Message().Parts {
				if p.Text != nil {
					texts = append(texts, *p.Text)
				}
			}
			if err := t.Artifact(a2a.Artifact{Name: "echo", Parts: []a2a.Part{a2a.TextPart(strings.Join(texts, " "))}}, false); err != nil {
				return err
			}
			return t.Complete()
		},
	}
}

type a2aTestEnv struct {
	app  *App
	addr string
	db   *sql.DB
}

func newA2ATestEnv(t *testing.T, cfg A2AConfig, opts ...AppOption) *a2aTestEnv {
	t.Helper()
	installA2AOwnerExtractor(t)
	db := sqliteDB(t)
	r := router.New()
	r.Use(a2aBearerAuth(a2aTestTokens))
	app := NewApp(append([]AppOption{WithDB(db), WithoutDefaultMiddleware(), WithRouter(r), WithA2A(cfg)}, opts...)...)
	notes := a2aNotesConfig()
	notes.Scope = &entity.ScopeConfig{OwnerField: "user_id"}
	notes.Fields = append(notes.Fields, schema.Field{Name: "user_id", Type: schema.String})
	app.Entity("notes", notes)
	addr, _ := startOnRandomPort(t, app)
	return &a2aTestEnv{app: app, addr: addr, db: db}
}

func (e *a2aTestEnv) seedNote(t *testing.T, id, userID, title string) {
	t.Helper()
	mustf(t, err2(e.db.Exec(`INSERT INTO notes (id, user_id, title) VALUES (?, ?, ?)`, id, userID, title)), "seed note %s", id)
}

func (e *a2aTestEnv) a2aRequest(t *testing.T, bearer, payload string) (int, []byte) {
	t.Helper()
	resp, body := postA2A(t, e.addr, bearer, payload)
	return resp.StatusCode, body
}

func a2aSendMessage(operation string, arguments map[string]any) string {
	data, _ := json.Marshal(map[string]any{"skill": "entity.notes", "operation": operation, "arguments": arguments})
	msg, _ := json.Marshal(map[string]any{"messageId": "m1", "role": "ROLE_USER", "parts": []map[string]any{{"data": json.RawMessage(data)}}})
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":%s}}`, msg)
}

func a2aTask(t *testing.T, body []byte) map[string]any {
	t.Helper()
	resp := unmarshalJSON[struct {
		Result struct {
			Task map[string]any `json:"task"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}](t, body)
	if resp.Error != nil {
		t.Fatalf("JSON-RPC error %d: %s (body %s)", resp.Error.Code, resp.Error.Message, body)
	}
	wantFalsef(t, resp.Result.Task == nil, "no task in result: %s", body)
	return resp.Result.Task
}

func taskState(task map[string]any) string {
	status, _ := task["status"].(map[string]any)
	state, _ := status["state"].(string)
	return state
}

func collectNoteTitles(v any, out *[]string) {
	switch node := v.(type) {
	case map[string]any:
		if title, ok := node["title"].(string); ok {
			*out = append(*out, title)
		}
		for _, val := range node {
			collectNoteTitles(val, out)
		}
	case []any:
		for _, val := range node {
			collectNoteTitles(val, out)
		}
	case string:
		if trimmed := strings.TrimSpace(node); strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			var inner any
			if json.Unmarshal([]byte(trimmed), &inner) == nil {
				collectNoteTitles(inner, out)
			}
		}
	}
}

func artifactTitles(t *testing.T, task map[string]any) []string {
	t.Helper()
	var titles []string
	arts, _ := task["artifacts"].([]any)
	for _, a := range arts {
		art, _ := a.(map[string]any)
		parts, _ := art["parts"].([]any)
		for _, p := range parts {
			var decoded any
			switch part := p.(type) {
			case map[string]any:
				decoded = part
			case string:
				if json.Unmarshal([]byte(part), &decoded) != nil {
					continue
				}
			}
			collectNoteTitles(decoded, &titles)
		}
	}
	return titles
}

// WithA2A mounts /a2a: a SendMessage to a hand-written skill returns a
// COMPLETED task with the artifact; GET is refused with 405; a caller
// with no principal gets HTTP 401 and JSON-RPC -31401.
func TestA2A_MountsExchange(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}})
	env.seedNote(t, "n1", "u-alice", "alice note")
	code, body := env.a2aRequest(t, "tok-alice", a2aEchoPayload("hello exchange"))
	task := wantA2ATaskState(t, code, body, "TASK_STATE_COMPLETED")
	arts, _ := task["artifacts"].([]any)
	wantEq(t, len(arts), 1, string(body))
	resp, err := http.Get("http://" + env.addr + "/a2a")
	mustf(t, err, "GET /a2a")
	resp.Body.Close()
	wantEq(t, resp.StatusCode, http.StatusMethodNotAllowed)
	code, body = env.a2aRequest(t, "", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"role":"ROLE_USER","parts":[{"text":"x"}]}}}`)
	wantEq(t, code, http.StatusUnauthorized, string(body))
	respErr := unmarshalJSON[struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}](t, body)
	wantEq(t, respErr.Error.Code, a2a.CodeUnauthenticated)
}

// The derived entity.notes skill runs the entity's MCP tools with the
// caller's credentials: alice's list returns exactly alice's rows, and
// an unknown operation is REJECTED naming the operations.
func TestA2A_EntitySkillOwnerScopedRoundTrip(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}})
	env.seedNote(t, "n1", "u-alice", "alice first")
	env.seedNote(t, "n2", "u-alice", "alice second")
	env.seedNote(t, "n3", "u-bob", "bob only")
	code, body := env.a2aRequest(t, "tok-alice", a2aSendMessage("list", map[string]any{}))
	task := wantA2ATaskState(t, code, body, "TASK_STATE_COMPLETED")
	titles := artifactTitles(t, task)
	wantFalsef(t, len(titles) != 2 || !slices.Contains(titles, "alice first") || !slices.Contains(titles, "alice second"), "SECURITY: alice's A2A list returned %v", titles)
	code, body = env.a2aRequest(t, "tok-alice", a2aSendMessage("purge", map[string]any{}))
	wantA2ATaskState(t, code, body, "TASK_STATE_REJECTED")
	wantContains(t, string(body), "list")
	wantContains(t, string(body), "get")
}

// The mutation guard's downstream precondition: an in-process MCP call
// with no request on its context is anonymous, and owner scoping must refuse it.
func TestA2A_EntityToolCallFailsAnonymous(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}})
	env.seedNote(t, "n1", "u-alice", "alice only")
	wantErr(t, err2(env.app.MCP.CallTool(context.Background(), "notes_list", map[string]any{})), "anonymous in-process notes_list succeeded")
}

// A2ASkills returns the hand-written and the derived entity skills,
// sorted by id; nil when WithA2A was never called.
func TestA2A_SkillsForCard(t *testing.T) {
	installA2AOwnerExtractor(t)
	app := NewApp(WithDB(sqliteDB(t)), WithA2A(A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}}))
	app.Entity("notes", a2aNotesConfig())
	skills := app.A2ASkills()
	var ids []string
	for _, sk := range skills {
		ids = append(ids, sk.ID)
	}
	wantTruef(t, slices.Equal(ids, []string{"echo", "entity.notes"}), "skill ids = %v", ids)
	for _, sk := range skills {
		if sk.ID == "entity.notes" {
			checkEq(t, sk.Name, "Notes records")
			for _, op := range []string{"list", "get", "create", "update", "delete"} {
				checkContains(t, sk.Description, "\n"+op+"(")
			}
			checkFalsef(t, len(sk.Examples) == 0 || !strings.Contains(sk.Examples[0], `"operation":"list"`), "examples: %v", sk.Examples)
		}
	}
	wantTrue(t, NewApp().A2ASkills() == nil, "A2ASkills without WithA2A must be nil")
}

// RoleAgent serves POST /a2a and does NOT serve entity REST routes.
func TestA2A_AgentRoleServesExchange(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}}, WithRole(RoleAgent))
	code, body := env.a2aRequest(t, "tok-alice", a2aEchoPayload("over the agent role"))
	wantA2ATaskState(t, code, body, "TASK_STATE_COMPLETED")
	resp, err := http.Get("http://" + env.addr + "/api/notes")
	mustf(t, err, "GET /api/notes")
	resp.Body.Close()
	wantEq(t, resp.StatusCode, http.StatusNotFound)
}

// A tool the server's call gate hides (a disabled module's) is refused through A2A too.
func TestA2A_GatedToolRefused(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}})
	env.seedNote(t, "n1", "u-alice", "alice only")
	env.app.MCP.SetCallGate(func(name string) error {
		if name == "notes_list" {
			return fmt.Errorf("module disabled")
		}
		return nil
	})
	t.Cleanup(func() { env.app.MCP.SetCallGate(nil) })
	code, body := env.a2aRequest(t, "tok-alice", a2aSendMessage("list", map[string]any{}))
	wantA2ATaskState(t, code, body, "TASK_STATE_FAILED")
	wantContains(t, string(body), "not found")
	wantNotContains(t, string(body), "unavailable")
}

// A message naming an unknown skill names only the skill the caller asked for.
func TestA2AUnknownSkillListsNothing(t *testing.T) {
	env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}}, WithMCPGate(a2aAdminOnlyGate))
	msg := strings.Replace(a2aSendMessage("list", map[string]any{}), `"entity.notes"`, `"zzz"`, 1)
	code, body := env.a2aRequest(t, "tok-alice", msg)
	wantA2ATaskState(t, code, body, "TASK_STATE_REJECTED")
	checkNotContains(t, string(body), "entity.notes")
	checkContains(t, string(body), `no skill named \"zzz\"`)
}
