package webmcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func assertErr(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil || (substr != "" && !strings.Contains(err.Error(), substr)) {
		t.Fatalf("err = %v, want error containing %q", err, substr)
	}
}

func validTool() Tool {
	return Tool{Name: "echo", Description: "Echoes its input.", Method: http.MethodPost, Path: "/api/echo"}
}

func toolAt(name, path string) Tool {
	tl := validTool()
	tl.Name, tl.Path = name, path
	return tl
}

func noopHandler() http.Handler {
	return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
}

func serve(rt *router.Router, method, path, body string, hdrs map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, req)
	return rec
}

func get(t *testing.T, rt *router.Router, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return serve(rt, http.MethodGet, path, "", nil, cookies...)
}

func mustMount(t *testing.T, h *Host, rt *router.Router, reg ScriptRegistrar, opts ...MountOption) string {
	t.Helper()
	u, err := h.Mount(rt, reg, opts...)
	must(t, err)
	return u
}

func mountedHost(t *testing.T, opts ...MountOption) (*router.Router, string) {
	t.Helper()
	h, rt := New(), router.New()
	must(t, h.Register(validTool()))
	return rt, mustMount(t, h, rt, nil, opts...)
}

type manifestDoc struct {
	Instructions string      `json:"instructions"`
	Groups       []groupInfo `json:"groups"`
	Tools        []Tool      `json:"tools"`
}

func readManifest(t *testing.T, rt *router.Router, path string) manifestDoc {
	t.Helper()
	rec := get(t, rt, path)
	check(t, rec.Code == http.StatusOK, "manifest %s: %d", path, rec.Code)
	var m manifestDoc
	must(t, json.Unmarshal(rec.Body.Bytes(), &m))
	return m
}

func manifestTools(t *testing.T, rt *router.Router) []Tool {
	t.Helper()
	return readManifest(t, rt, ManifestRoute).Tools
}

func assertETag304(t *testing.T, rt *router.Router, path, etag string) {
	t.Helper()
	check(t, etag != "", "%s has no ETag", path)
	rec := serve(rt, http.MethodGet, path, "", map[string]string{"If-None-Match": `"stale", ` + etag})
	check(t, rec.Code == http.StatusNotModified, "%s revalidation: %d", path, rec.Code)
}

func requireRole(role string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie("session")
			if err != nil || c.Value == "" {
				http.Error(w, "sign in", http.StatusUnauthorized)
				return
			}
			if c.Value != role {
				http.Error(w, "wrong role", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func sessionIs(val string) func(*http.Request) bool {
	return func(r *http.Request) bool { c, err := r.Cookie("session"); return err == nil && c.Value == val }
}

type recordingRegistrar struct{ srcs []string }

func (r *recordingRegistrar) RegisterExternalScript(src string) error {
	r.srcs = append(r.srcs, src)
	return nil
}

type failingRegistrar struct{}

func (failingRegistrar) RegisterExternalScript(string) error { return fmt.Errorf("rail closed") }

type plainRegistrar struct{}

func (plainRegistrar) RegisterExternalScript(string) error { return nil }

type homeScreen struct{}

func (homeScreen) Render() render.HTML         { return html.Div(html.DivConfig{}, render.Text("hi")) }
func (homeScreen) SetParams(map[string]string) {}

type eventLog struct{ events []ToolEvent }

func (l *eventLog) observe(ev ToolEvent) { l.events = append(l.events, ev) }
func (l *eventLog) byPhase(p ToolPhase) (out []ToolEvent) {
	for _, ev := range l.events {
		if ev.Phase == p {
			out = append(out, ev)
		}
	}
	return out
}

func runNode(t *testing.T, script string) []byte {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("running the bridge requires Node.js")
	}
	cmd := exec.CommandContext(t.Context(), node)
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	check(t, err == nil, "node: %v\n%s", err, out)
	return out
}

func servedBridgeFor(t *testing.T, tools ...Tool) string {
	t.Helper()
	h, rt := New(), router.New()
	for _, tl := range tools {
		must(t, h.Register(tl))
	}
	return get(t, rt, mustMount(t, h, rt, nil)).Body.String()
}

func observedPost(t *testing.T, handler http.Handler, opts ...HandleOption) ([]ToolEvent, *httptest.ResponseRecorder) {
	t.Helper()
	var log eventLog
	h, rt := New(WithObserver(log.observe)), router.New()
	must(t, h.Handle(rt, validTool(), handler, opts...))
	mustMount(t, h, rt, nil)
	rec := serve(rt, http.MethodPost, "/api/echo", "", map[string]string{MarkerHeader: "1"})
	return log.byPhase(PhaseInvoke), rec
}

func TestRegisterEnforcesToolNameGrammar(t *testing.T) {
	h := New()
	for _, bad := range []string{"", " echo", "create note", "café", "a/b", "a:b", strings.Repeat("x", 129)} {
		assertErr(t, h.Register(toolAt(bad, "/api/echo")), "")
	}
	for i, good := range []string{"echo", "Create.Note_v2-x", strings.Repeat("x", 128)} {
		must(t, h.Register(toolAt(good, fmt.Sprintf("/api/echo%d", i))))
	}
}

func TestRegisterRejectsEmptyDescription(t *testing.T) {
	tl := validTool()
	tl.Description = "  "
	assertErr(t, New().Register(tl), "")
}

func TestRegisterRejectsDuplicateName(t *testing.T) {
	h := New()
	must(t, h.Register(validTool()))
	assertErr(t, h.Register(validTool()), "duplicate")
}

func TestRegisterRejectsBadMethod(t *testing.T) {
	tl := validTool()
	tl.Method = "TRACE"
	assertErr(t, New().Register(tl), "")
}

func TestRegisterRejectsBadPaths(t *testing.T) {
	h := New()
	for _, p := range []string{
		"", "api/echo", "//evil.example/x", "https://evil.example/x", "/api/../admin", "/api/./echo",
		"/api\\echo", "/api/echo#frag", "/api/\x00echo", "/api/%2e%2e/admin", "/api/%2E%2E/admin",
		"/api/echo%5Cadmin", "/api/%00echo", "/api/%zzbad",
	} {
		assertErr(t, h.Register(toolAt("echo", p)), "")
	}
	must(t, h.Register(toolAt("echo", "/api/echo?mode=fast")))
}

func TestRegisterRejectsNonObjectSchema(t *testing.T) {
	for _, s := range []string{`"str"`, `[1]`, `{broken`} {
		tl := validTool()
		tl.InputSchema = json.RawMessage(s)
		assertErr(t, New().Register(tl), "")
	}
}

func TestMountRefusesZeroTools(t *testing.T) {
	_, err := New().Mount(router.New(), nil)
	assertErr(t, err, "")
}

func TestMountRefusesDoubleMount(t *testing.T) {
	h, rt := New(), router.New()
	must(t, h.Register(validTool()))
	mustMount(t, h, rt, nil)
	_, err := h.Mount(rt, nil)
	assertErr(t, err, "")
}

func TestRegisterAfterMountRefused(t *testing.T) {
	h := New()
	must(t, h.Register(validTool()))
	mustMount(t, h, router.New(), nil)
	assertErr(t, h.Register(toolAt("late", "/api/echo")), "")
}

func TestMountFailureLeavesHostRemountable(t *testing.T) {
	h, rt := New(), router.New()
	must(t, h.Register(validTool()))
	_, err := h.Mount(rt, failingRegistrar{})
	assertErr(t, err, "")
	check(t, get(t, rt, ScriptRoute).Code != http.StatusOK, "failed Mount left script serving")
	must(t, h.Register(toolAt("late", "/api/late")))
	mustMount(t, h, rt, nil)
	rec := get(t, rt, ScriptRoute)
	check(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `\"name\":\"late\"`), "remounted script: %d", rec.Code)
}

func TestMountOnGroupedRouterCarriesThePrefix(t *testing.T) {
	h, root, reg := New(), router.New(), &recordingRegistrar{}
	must(t, h.Register(validTool()))
	u := mustMount(t, h, root.Group("/v1"), reg)
	check(t, strings.HasPrefix(u, "/v1"+ScriptRoute+"?v="), "script URL %q lacks prefix", u)
	check(t, get(t, root, "/v1"+ScriptRoute).Code == http.StatusOK && get(t, root, "/v1"+ManifestRoute).Code == http.StatusOK, "prefixed routes not 200")
}

func TestMountConflictDetectionSeesGroupPrefix(t *testing.T) {
	h, root, reg := New(), router.New(), &recordingRegistrar{}
	must(t, h.Register(validTool()))
	grp := root.Group("/v1")
	grp.Get(ManifestRoute, http.NotFoundHandler())
	_, err := h.Mount(grp, reg)
	assertErr(t, err, "")
	check(t, len(reg.srcs) == 0, "failed Mount touched rail: %v", reg.srcs)
}

func TestRegisterClonesInputSchema(t *testing.T) {
	h, rt, sk := New(), router.New(), json.RawMessage(`{"type":"object"}`)
	tl := validTool()
	tl.InputSchema = sk
	must(t, h.Register(tl))
	copy(sk, `X"type":"objec`)
	mustMount(t, h, rt, nil)
	check(t, string(manifestTools(t, rt)[0].InputSchema) == `{"type":"object"}`, "schema aliased caller")
}

func TestMountRefusesConflictingRoutes(t *testing.T) {
	h, rt, reg := New(), router.New(), &recordingRegistrar{}
	must(t, h.Register(validTool()))
	rt.Get(ManifestRoute, http.NotFoundHandler())
	_, err := h.Mount(rt, reg)
	assertErr(t, err, "")
	check(t, len(reg.srcs) == 0, "failed Mount touched rail: %v", reg.srcs)
	mustMount(t, h, router.New(), nil)
}

func TestScriptEscapesHostileToolFields(t *testing.T) {
	h, rt := New(), router.New()
	tl := validTool()
	tl.Title = "</script><script>alert(1)</script>"
	tl.Description = "line sep \u2028 quoted \" back\\slash \u2029 end"
	tl.InputSchema = json.RawMessage("{\"type\":\"object\",\"description\":\"</script> end\"}")
	must(t, h.Register(tl))
	mustMount(t, h, rt, nil)
	body := get(t, rt, ScriptRoute).Body.String()
	for _, bad := range []string{"</script>", "\u2028", "\u2029"} {
		check(t, !strings.Contains(body, bad), "raw %q reached script", bad)
	}
	for _, want := range []string{`\\u003c/script\\u003e`, `\\u2028`, `\\u2029`} {
		check(t, strings.Contains(body, want), "escaped %q missing", want)
	}
}

func TestMountServesScriptAndManifest(t *testing.T) {
	h, rt, reg := New(), router.New(), &recordingRegistrar{}
	tl := validTool()
	tl.Title = "Echo"
	tl.InputSchema = json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`)
	must(t, h.Register(tl))
	u := mustMount(t, h, rt, reg)
	check(t, len(reg.srcs) == 1 && reg.srcs[0] == u && strings.HasPrefix(u, ScriptRoute+"?v="), "registrar=%v url=%q", reg.srcs, u)
	rec := get(t, rt, ScriptRoute)
	body := rec.Body.String()
	check(t, rec.Code == http.StatusOK && !strings.Contains(body, toolsPlaceholder) && strings.Contains(body, "JSON.parse(") &&
		strings.Contains(body, `\"name\":\"echo\"`) && strings.Contains(body, `\"title\":\"Echo\"`) && strings.HasPrefix(rec.Header().Get("Content-Type"), "application/javascript"), "bad script: %d", rec.Code)
	mRec := get(t, rt, ManifestRoute)
	tools := manifestTools(t, rt)
	check(t, len(tools) == 1 && tools[0].Name == "echo" && tools[0].Method == http.MethodPost, "manifest tools: %+v", tools)
	assertETag304(t, rt, ManifestRoute, mRec.Header().Get("ETag"))
}

func TestManifestCarriesAnnotationHints(t *testing.T) {
	h, rt := New(), router.New()
	tl := validTool()
	tl.ReadOnlyHint, tl.UntrustedContentHint, tl.ConsequentialHint, tl.Debugging = true, true, true, true
	must(t, h.Register(tl))
	must(t, h.Register(toolAt("plain", "/api/plain")))
	mustMount(t, h, rt, nil)
	tools := manifestTools(t, rt)
	check(t, tools[0].ReadOnlyHint && tools[0].UntrustedContentHint && tools[0].ConsequentialHint && tools[0].Debugging, "hints lost: %+v", tools[0])
	raw, _ := json.Marshal(tools[1])
	for _, name := range []string{"readOnlyHint", "untrustedContentHint", "consequentialHint", "debugging"} {
		check(t, !strings.Contains(string(raw), name), "unhinted tool serialized %s", name)
	}
}

func TestMountDefaultsMethodAndSchema(t *testing.T) {
	h, rt := New(), router.New()
	tl := validTool()
	tl.Method, tl.InputSchema = "", nil
	must(t, h.Register(tl))
	mustMount(t, h, rt, nil)
	got := manifestTools(t, rt)[0]
	check(t, got.Method == http.MethodPost && string(got.InputSchema) == defaultInputSchema, "defaults: %+v", got)
}

func TestHandleBindsDeclarationAndRoute(t *testing.T) {
	h, rt, handled := New(), router.New(), ""
	must(t, h.Handle(rt, Tool{
		Name: "create_note", Description: "Creates a note.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"}},"required":["body"]}`),
		Method:      http.MethodPost, Path: "/api/notes",
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		handled = in.Body
		_, _ = w.Write([]byte(`{"ok":true}`))
	})))
	mustMount(t, h, rt, nil)
	rec := serve(rt, http.MethodPost, "/api/notes", `{"body":"hi"}`, nil)
	check(t, rec.Code == http.StatusOK && handled == "hi", "route: %d %q", rec.Code, handled)
	tools := manifestTools(t, rt)
	check(t, len(tools) == 1 && tools[0].Name == "create_note" && tools[0].Method == http.MethodPost && tools[0].Path == "/api/notes", "manifest: %+v", tools)
}

func TestHandleGETBindsQueryParams(t *testing.T) {
	h, rt := New(), router.New()
	must(t, h.Handle(rt, Tool{Name: "search", Description: "Searches.", Method: http.MethodGet, Path: "/api/search?source=baked"},
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"q":%q,"source":%q}`, r.URL.Query().Get("q"), r.URL.Query().Get("source"))
		})))
	mustMount(t, h, rt, nil)
	rec := get(t, rt, "/api/search?q=gopher&source=agent")
	check(t, rec.Code == http.StatusOK && rec.Body.String() == `{"q":"gopher","source":"agent"}`, "query: %d %s", rec.Code, rec.Body.String())
}

func TestHandleAppliesHTTPMiddlewareOutermostFirst(t *testing.T) {
	h, rt := New(), router.New()
	var order []string
	auth := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Role") != "support" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			order = append(order, "auth")
			next.ServeHTTP(w, r)
		})
	}
	logMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			order = append(order, "log")
			next.ServeHTTP(w, r)
		})
	}
	must(t, h.Handle(rt, validTool(), http.HandlerFunc(func(http.ResponseWriter, *http.Request) { order = append(order, "handler") }), WithHTTPMiddleware(auth, logMW)))
	mustMount(t, h, rt, nil)
	serve(rt, http.MethodPost, "/api/echo", "", map[string]string{"X-Role": "support"})
	check(t, strings.Join(order, ",") == "auth,log,handler", "order: %v", order)
	order = nil
	rec := serve(rt, http.MethodPost, "/api/echo", "", nil)
	check(t, rec.Code == http.StatusForbidden && len(order) == 0, "unauth: %d %v", rec.Code, order)
}

func TestHandleRejectsDuplicateRoute(t *testing.T) {
	h, rt := New(), router.New()
	must(t, h.Handle(rt, toolAt("echo_a", "/api/echo"), noopHandler()))
	assertErr(t, h.Handle(rt, toolAt("echo_b", "/api/echo"), noopHandler()), "already registered")
	mustMount(t, h, rt, nil)
	tools := manifestTools(t, rt)
	check(t, len(tools) == 1 && tools[0].Name == "echo_a", "manifest: %+v", tools)
}

func TestHandleRejectsExistingRouterRoute(t *testing.T) {
	h, rt := New(), router.New()
	rt.Post("/api/echo", noopHandler())
	assertErr(t, h.Handle(rt, validTool(), noopHandler()), "already registered")
	must(t, h.Register(toolAt("echo", "/api/echo2")))
	mustMount(t, h, rt, nil)
	tools := manifestTools(t, rt)
	check(t, len(tools) == 1 && tools[0].Path == "/api/echo2", "manifest: %+v", tools)
}

func TestHandleRejectsDuplicateToolName(t *testing.T) {
	h, rt := New(), router.New()
	must(t, h.Handle(rt, validTool(), noopHandler()))
	assertErr(t, h.Handle(rt, toolAt("echo", "/api/echo2"), noopHandler()), "duplicate")
	check(t, serve(rt, http.MethodPost, "/api/echo2", "", nil).Code == http.StatusNotFound, "refused handle left route")
}

func TestHandleRefusedAfterMount(t *testing.T) {
	h, rt := New(), router.New()
	must(t, h.Handle(rt, validTool(), noopHandler()))
	mustMount(t, h, rt, nil)
	assertErr(t, h.Handle(rt, toolAt("late", "/api/late"), noopHandler()), "froze")
}

func TestHandleOnGroupedRouterKeepsPrefix(t *testing.T) {
	h, root := New(), router.New()
	grp := root.Group("/v1")
	must(t, h.Handle(grp, validTool(), okHandler()))
	mustMount(t, h, grp, nil)
	check(t, readManifest(t, root, "/v1"+ManifestRoute).Tools[0].Path == "/v1/api/echo", "grouped path mismatch")
	rec := serve(root, http.MethodPost, "/v1/api/echo", "", nil)
	check(t, rec.Code == http.StatusOK && rec.Body.String() == "ok", "grouped route: %d %q", rec.Code, rec.Body.String())
}

func TestHandleConditionalRegistrationIsAtomic(t *testing.T) {
	run := func(enabled bool, wantCode, wantTools int) {
		h, rt := New(), router.New()
		must(t, h.Register(toolAt("baseline", "/api/baseline")))
		if enabled {
			must(t, h.Handle(rt, Tool{Name: "diag_ping", Description: "Diagnostics ping.", Method: http.MethodGet, Path: "/api/diag"}, noopHandler()))
		}
		mustMount(t, h, rt, nil)
		rec, tools := get(t, rt, "/api/diag"), manifestTools(t, rt)
		check(t, rec.Code == wantCode && len(tools) == wantTools && (enabled || tools[0].Name == "baseline"), "enabled=%v: %d %+v", enabled, rec.Code, tools)
	}
	run(false, http.StatusNotFound, 1)
	run(true, http.StatusOK, 2)
}

func TestHandleOverlappingPatternsIsAnError(t *testing.T) {
	h, rt := New(), router.New()
	first, second := toolAt("get_by_id", "/api/{id}"), toolAt("get_by_name", "/api/{name}")
	first.Method, second.Method = http.MethodGet, http.MethodGet
	must(t, h.Handle(rt, first, noopHandler()))
	done := make(chan error, 1)
	go func() { done <- h.Handle(rt, second, noopHandler()) }()
	select {
	case err := <-done:
		assertErr(t, err, "conflicts")
	case <-time.After(5 * time.Second):
		t.Fatal("Handle hung on overlapping pattern")
	}
	check(t, len(h.tools) == 1, "failed Handle registered tool: %d", len(h.tools))
	must(t, h.Register(toolAt("still_works", "/api/other")))
}

func TestGroupedToolPathReachesRoute(t *testing.T) {
	h, root, gotMode := New(), router.New(), ""
	must(t, h.Handle(root.Group("/v1"), toolAt("echo", "/api/echo?mode=fast"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMode = r.URL.Query().Get("mode")
		_, _ = w.Write([]byte("ok"))
	})))
	mustMount(t, h, root, nil)
	tools := manifestTools(t, root)
	check(t, len(tools) == 1 && tools[0].Path == "/v1/api/echo?mode=fast", "manifest: %+v", tools)
	rec := serve(root, tools[0].Method, tools[0].Path, "", nil)
	check(t, rec.Code == http.StatusOK && gotMode == "fast", "code=%d mode=%q", rec.Code, gotMode)
}

func TestExamplesValidateAgainstSchema(t *testing.T) {
	sk := json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"},"count":{"type":"integer"}},"required":["body"]}`)
	h, rt := New(), router.New()
	good := validTool()
	good.InputSchema = sk
	good.Examples = []Example{{Summary: "One body", Input: json.RawMessage(`{"body":"hi","count":2}`)}, {Summary: "Body only"}}
	must(t, h.Register(good))
	for _, in := range []string{`["body"]`, `{"count":1}`, `{"body":13}`, `{"body":"hi","count":1.5}`, `{`} {
		tl := validTool()
		tl.InputSchema, tl.Examples = sk, []Example{{Input: json.RawMessage(in)}}
		assertErr(t, New().Register(tl), "example 0")
	}
	mustMount(t, h, rt, nil)
	check(t, strings.Contains(get(t, rt, ManifestRoute).Body.String(), `"summary":"One body"`), "manifest lost examples")
}

func TestExamplesClonedFromCaller(t *testing.T) {
	h, rt, in := New(), router.New(), json.RawMessage(`{"body":"hi"}`)
	tl := validTool()
	tl.InputSchema = json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"}},"required":["body"]}`)
	tl.Examples = []Example{{Summary: "a", Input: in}}
	must(t, h.Register(tl))
	copy(in, `X"body":"by`)
	tl.Examples[0].Summary = "b"
	mustMount(t, h, rt, nil)
	ex := manifestTools(t, rt)[0].Examples[0]
	check(t, ex.Summary == "a" && string(ex.Input) == `{"body":"hi"}`, "example aliased: %+v", ex)
}

func TestOutputSchemaValidatedAndPreserved(t *testing.T) {
	bad := validTool()
	bad.OutputSchema = json.RawMessage(`["not","an","object"]`)
	assertErr(t, New().Register(bad), "")
	h, rt, out := New(), router.New(), json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`)
	tl := validTool()
	tl.OutputSchema = out
	must(t, h.Register(tl))
	copy(out, `XXXX{"type":"objec`)
	mustMount(t, h, rt, nil)
	check(t, string(manifestTools(t, rt)[0].OutputSchema) == `{"type":"object","properties":{"msg":{"type":"string"}}}`, "output schema lost/aliased")
}

func TestGroupsOrganizeWithoutRenaming(t *testing.T) {
	h, rt := New(), router.New()
	scene := h.Group("scene", WithDescription("Ground targets before guidance."), WithPreferredFirst("inspect_scene"))
	must(t, scene.Register(Tool{Name: "inspect_scene", Description: "Inspects the scene.", Method: http.MethodGet, Path: "/api/scene/inspect"}))
	must(t, scene.Handle(rt, Tool{Name: "draw_arrow", Description: "Points at a target.", Method: http.MethodPost, Path: "/api/scene/arrow"}, okHandler()))
	must(t, h.Register(validTool()))
	mustMount(t, h, rt, nil)
	m := readManifest(t, rt, ManifestRoute)
	check(t, len(m.Groups) == 1 && m.Groups[0] == (groupInfo{"scene", "Ground targets before guidance.", "inspect_scene"}), "groups: %+v", m.Groups)
	check(t, m.Tools[0].Name == "inspect_scene" && m.Tools[0].Group == "scene" && m.Tools[2].Name == "echo" && m.Tools[2].Group == "", "tools: %+v", m.Tools)
	check(t, serve(rt, http.MethodPost, "/api/scene/arrow", "", nil).Code == http.StatusOK, "grouped route failed")
}

func TestGroupValidationFailsMount(t *testing.T) {
	h, rt := New(), router.New()
	must(t, h.Group("scene", WithPreferredFirst("inspect_scene")).Register(validTool()))
	_, err := h.Mount(rt, nil)
	assertErr(t, err, "prefers")
	check(t, get(t, rt, ManifestRoute).Code != http.StatusOK, "failed mount left manifest serving")
	tl := validTool()
	tl.Group = "ghost"
	assertErr(t, New().Register(tl), "never declared")
	h3 := New()
	must(t, h3.Group("dupe").Register(validTool()))
	assertErr(t, h3.Group("dupe").Register(toolAt("second", "/api/second")), "duplicate group")
}

func TestInstructionsGenerateOrientationTool(t *testing.T) {
	const text = "Inspect before mutating. Verify delivery from backend state, never from command success."
	h, rt := New(WithInstructions(text)), router.New()
	must(t, h.Register(validTool()))
	tl := toolAt(InstructionsToolName, "/api/mine")
	assertErr(t, h.Register(tl), "reserves")
	mustMount(t, h, rt, nil)
	m := readManifest(t, rt, ManifestRoute)
	check(t, m.Instructions == text && len(m.Tools) == 2, "manifest=%+v", m)
	ot := m.Tools[1]
	check(t, ot.Name == InstructionsToolName && ot.ReadOnlyHint && ot.Method == http.MethodGet && ot.Path == InstructionsRoute && string(ot.InputSchema) == defaultInputSchema, "ot=%+v", ot)
	rec := get(t, rt, InstructionsRoute)
	check(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), text), "instructions route: %d", rec.Code)
	h2, rt2 := New(), router.New()
	must(t, h2.Register(tl))
	mustMount(t, h2, rt2, nil)
	check(t, get(t, rt2, InstructionsRoute).Code == http.StatusNotFound, "unexpected instructions route")
}

func TestInstructionsRouteFollowsAssetPolicies(t *testing.T) {
	h, rt := New(WithInstructions("wired")), router.New()
	must(t, h.Register(validTool()))
	mustMount(t, h, rt, nil, WithAssetAuthorization(requireRole("support")), WithPageScope(sessionIs("support")))
	check(t, get(t, rt, InstructionsRoute).Code == http.StatusUnauthorized, "anon instructions not 401")
	rec := get(t, rt, InstructionsRoute, &http.Cookie{Name: "session", Value: "support"})
	check(t, rec.Code == http.StatusOK && rec.Header().Get("Cache-Control") == privateCache, "support instructions: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
}

func TestLargeCatalogCarriesInstructions(t *testing.T) {
	const first, text = "inspect_scene", "Always inspect the scene before drawing anything. Verify delivery from backend state."
	h, rt := New(WithInstructions(text)), router.New()
	scene := h.Group("scene", WithDescription("Ground targets before guidance."), WithPreferredFirst(first))
	must(t, scene.Register(Tool{Name: first, Description: "Inspects the scene.", Method: http.MethodGet, Path: "/api/scene/inspect", ReadOnlyHint: true}))
	for i := range 24 {
		tl := Tool{
			Name: fmt.Sprintf("draw_shape_%02d", i), Description: fmt.Sprintf("Draws shape %d.", i),
			Method: http.MethodPost, Path: fmt.Sprintf("/api/scene/shape/%d", i),
			Examples:             []Example{{Summary: "Point at a confirmed target", Input: json.RawMessage(`{"target":"power-button"}`)}},
			OutputSchema:         json.RawMessage(`{"type":"object","properties":{"drawn":{"type":"boolean"}}}`),
			UntrustedContentHint: true,
		}
		if i%2 == 0 {
			must(t, scene.Register(tl))
		} else {
			must(t, h.Register(tl))
		}
	}
	mustMount(t, h, rt, nil)
	m := readManifest(t, rt, ManifestRoute)
	check(t, len(m.Tools) == 26 && m.Instructions == text && m.Groups[0].PreferredFirst == first, "metadata lost: %d", len(m.Tools))
	body := get(t, rt, ScriptRoute).Body.String()
	for _, want := range []string{`\"group\":\"scene\"`, `\"summary\":\"Point at a confirmed target\"`, `\"outputSchema\"`} {
		check(t, strings.Contains(body, want), "bridge lost %s", want)
	}
}

func TestRegisterFailuresReachObserver(t *testing.T) {
	var log eventLog
	h := New(WithObserver(log.observe))
	must(t, h.Register(validTool()))
	assertErr(t, h.Register(toolAt("bad_path", "not/absolute")), "")
	assertErr(t, h.Register(validTool()), "")
	mustMount(t, h, router.New(), nil)
	assertErr(t, h.Register(toolAt("late", "/api/late")), "")
	got := log.byPhase(PhaseRegister)
	want := []struct{ name, class string }{{"bad_path", "path"}, {"echo", "duplicate_name"}, {"late", "after_mount"}}
	check(t, len(got) == 3 && len(log.events) == 3, "events=%+v", log.events)
	for i, w := range want {
		check(t, got[i].Name == w.name && got[i].ErrClass == w.class && got[i].Method != "" && got[i].Path != "", "event %d = %+v", i, got[i])
	}
}

func TestHandleFailuresReachObserver(t *testing.T) {
	var log eventLog
	h, rt := New(WithObserver(log.observe)), router.New()
	must(t, h.Handle(rt, validTool(), noopHandler()))
	assertErr(t, h.Handle(rt, toolAt("second", "/api/echo"), noopHandler()), "")
	got := log.byPhase(PhaseRegister)
	check(t, len(got) == 1 && got[0].Name == "second" && got[0].ErrClass == "route_conflict", "events: %+v", got)
}

func TestObserverReportsMarkedCallsOnly(t *testing.T) {
	var log eventLog
	h, rt, hits := New(WithObserver(log.observe)), router.New(), 0
	must(t, h.Handle(rt, validTool(), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	})))
	mustMount(t, h, rt, nil)
	for _, hdr := range []map[string]string{nil, {MarkerHeader: "1"}, nil, {MarkerHeader: "1"}} {
		serve(rt, http.MethodPost, "/api/echo", "", hdr)
	}
	inv := log.byPhase(PhaseInvoke)
	check(t, hits == 4 && len(inv) == 2, "hits=%d inv=%+v", hits, inv)
	for _, ev := range inv {
		check(t, ev.Name == "echo" && ev.Method == http.MethodPost && ev.Path == "/api/echo" && ev.StatusCode == http.StatusOK && ev.ErrClass == "" && ev.Duration >= 0 && ev.InvocationID != "", "ev=%+v", ev)
	}
}

func TestObserverEventsNeverCarryInputs(t *testing.T) {
	const secret = "hunter2-super-secret-token"
	var log eventLog
	h, rt := New(WithObserver(log.observe)), router.New()
	must(t, h.Handle(rt, Tool{Name: "echo", Description: "Echoes.", Method: http.MethodGet, Path: "/api/echo"}, okHandler()))
	mustMount(t, h, rt, nil)
	serve(rt, http.MethodGet, "/api/echo?token="+secret, "", map[string]string{MarkerHeader: "1"}) // not-a-secret: test fixture
	events := log.byPhase(PhaseInvoke)
	check(t, len(events) == 1 && events[0].Path == "/api/echo", "events=%+v", events)
	s := fmt.Sprint(log.events)
	check(t, !strings.Contains(s, secret) && !strings.Contains(s, "token"), "observer leaked: %s", s)
}

func TestObserverReportsErrorClasses(t *testing.T) {
	inv, _ := observedPost(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) }))
	check(t, len(inv) == 1 && inv[0].StatusCode == http.StatusInternalServerError && inv[0].ErrClass == "http_500", "events: %+v", inv)
}

func TestInvocationIDCorrelatesEventAndHandler(t *testing.T) {
	var log eventLog
	h, rt, ack := New(WithObserver(log.observe)), router.New(), ""
	must(t, h.Handle(rt, validTool(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ack = "ack:" + InvocationID(r.Context())
		_, _ = w.Write([]byte("ok"))
	})))
	mustMount(t, h, rt, nil)
	rec := serve(rt, http.MethodPost, "/api/echo", "", map[string]string{MarkerHeader: "1"})
	inv := log.byPhase(PhaseInvoke)
	check(t, len(inv) == 1 && inv[0].InvocationID != "" && rec.Header().Get(InvocationHeader) == inv[0].InvocationID && ack == "ack:"+inv[0].InvocationID, "correlation mismatch")
	req := httptest.NewRequest(http.MethodPost, "/api/echo", nil)
	req = req.WithContext(context.WithValue(req.Context(), invocationKey{}, "nope"))
	rec = httptest.NewRecorder()
	rt.ServeHTTP(rec, req)
	check(t, rec.Header().Get(InvocationHeader) == "", "unmarked call got invocation header")
}

func TestBridgeDebugLiteralIsOptIn(t *testing.T) {
	rt, u := mountedHost(t)
	check(t, strings.Contains(get(t, rt, u).Body.String(), "const debug = false;"), "default bridge debug")
	rt2, u2 := mountedHost(t, WithBridgeDebug())
	check(t, strings.Contains(get(t, rt2, u2).Body.String(), "const debug = true;"), "WithBridgeDebug")
}

type deadlineBase struct {
	*httptest.ResponseRecorder
	set bool
}

func (d *deadlineBase) SetWriteDeadline(time.Time) error { d.set = true; return nil }

func TestStatusRecorderReachesDeadline(t *testing.T) {
	base := &deadlineBase{ResponseRecorder: httptest.NewRecorder()}
	err := http.NewResponseController(&statusRecorder{ResponseWriter: base}).SetWriteDeadline(time.Now().Add(time.Second))
	check(t, err == nil && base.set, "SetWriteDeadline: %v (reached %v)", err, base.set)
}

func TestObserverReportsStatusAfterHints(t *testing.T) {
	inv, _ := observedPost(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusConflict)
	}))
	check(t, len(inv) == 1 && inv[0].StatusCode == http.StatusConflict && inv[0].ErrClass == "http_409", "events: %+v", inv)
}

type sendfileRecorder struct {
	*httptest.ResponseRecorder
	readFrom bool
}

func (r *sendfileRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.readFrom = true
	return io.Copy(r.ResponseRecorder, src)
}

type failedToolFlush struct{ *httptest.ResponseRecorder }

func (*failedToolFlush) FlushError() error { return io.ErrClosedPipe }

func TestStatusRecorderLatchesOnFlush(t *testing.T) {
	rec := &statusRecorder{ResponseWriter: httptest.NewRecorder()}
	rec.Flush()
	rec.WriteHeader(http.StatusInternalServerError)
	check(t, rec.status == http.StatusOK, "status=%d", rec.status)
}

func TestStatusRecorderPropagatesFlushError(t *testing.T) {
	rec := &statusRecorder{ResponseWriter: &failedToolFlush{httptest.NewRecorder()}}
	check(t, errors.Is(http.NewResponseController(rec).Flush(), io.ErrClosedPipe), "flush error not propagated")
	rec.WriteHeader(http.StatusInternalServerError)
	check(t, rec.status == http.StatusOK, "status=%d", rec.status)
}

func TestStatusRecorderKeepsReadFrom(t *testing.T) {
	inner := &sendfileRecorder{ResponseRecorder: httptest.NewRecorder()}
	rec := &statusRecorder{ResponseWriter: inner}
	_, err := io.Copy(rec, io.LimitReader(strings.NewReader("x"), 1))
	must(t, err)
	check(t, inner.readFrom && rec.status == http.StatusOK, "readFrom=%v status=%d", inner.readFrom, rec.status)
}

func TestDefaultMountKeepsPublicPolicies(t *testing.T) {
	rt, scriptURL := mountedHost(t)
	rec := get(t, rt, scriptURL)
	check(t, rec.Header().Get("Cache-Control") == "public, max-age=31536000, immutable" && strings.HasPrefix(rec.Header().Get("Content-Type"), "application/javascript"), "script headers: %v", rec.Header())
	assertETag304(t, rt, scriptURL, rec.Header().Get("ETag"))
	rec = get(t, rt, ManifestRoute)
	check(t, rec.Header().Get("Cache-Control") == "no-cache" && rec.Header().Get("ETag") != "" && strings.Contains(rec.Body.String(), `"name":"echo"`), "manifest: %v", rec.Header())
}

func TestAssetAuthorizationGuardsAssets(t *testing.T) {
	rt, scriptURL := mountedHost(t, WithPolyfill(), WithAssetAuthorization(requireRole("support")))
	support, operator := &http.Cookie{Name: "session", Value: "support"}, &http.Cookie{Name: "session", Value: "operator"}
	for _, path := range []string{scriptURL, ManifestRoute} {
		check(t, get(t, rt, path).Code == http.StatusUnauthorized && get(t, rt, path, operator).Code == http.StatusForbidden && get(t, rt, path, support).Code == http.StatusOK, "auth guard on %s", path)
	}
}

func TestPolyfillChangesOnlyBridgeAsset(t *testing.T) {
	plain, plainURL := mountedHost(t)
	fallback, fallbackURL := mountedHost(t, WithPolyfill())
	check(t, plainURL != fallbackURL && !strings.Contains(get(t, plain, plainURL).Body.String(), polyfillJS) &&
		strings.Contains(get(t, fallback, fallbackURL).Body.String(), polyfillJS) &&
		get(t, plain, ManifestRoute).Body.String() == get(t, fallback, ManifestRoute).Body.String(), "polyfill isolation")
}

func TestAuthenticatedAssetsNotSharedCacheable(t *testing.T) {
	for name, opt := range map[string]MountOption{
		"asset-authorization": WithAssetAuthorization(requireRole("support")),
		"page-scope":          WithPageScope(sessionIs("support")),
	} {
		rt, scriptURL := mountedHost(t, opt)
		for _, path := range []string{scriptURL, ManifestRoute} {
			rec := get(t, rt, path, &http.Cookie{Name: "session", Value: "support"})
			check(t, rec.Code == http.StatusOK && rec.Header().Get("Cache-Control") == privateCache, "%s %s: %d %q", name, path, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
}

func TestPrivateAssetsOptionSetsNoStore(t *testing.T) {
	rt, scriptURL := mountedHost(t, WithPrivateAssets())
	for _, path := range []string{scriptURL, ManifestRoute} {
		rec := get(t, rt, path)
		check(t, rec.Header().Get("Cache-Control") == privateCache, "%s cc=%q", path, rec.Header().Get("Cache-Control"))
		assertETag304(t, rt, path, rec.Header().Get("ETag"))
	}
}

func TestPageScopeServesNothingOutOfScope(t *testing.T) {
	rt, scriptURL := mountedHost(t, WithPageScope(sessionIs("support")))
	anon := get(t, rt, scriptURL)
	check(t, anon.Code == http.StatusOK && anon.Body.Len() == 0 && anon.Header().Get("Cache-Control") == privateCache, "out-of-scope script")
	check(t, get(t, rt, ManifestRoute).Body.String() == `{"tools":[]}`, "out-of-scope manifest")
	sup := &http.Cookie{Name: "session", Value: "support"}
	check(t, strings.Contains(get(t, rt, scriptURL, sup).Body.String(), `\"name\":\"echo\"`) && strings.Contains(get(t, rt, ManifestRoute, sup).Body.String(), `"name":"echo"`), "in-scope missing echo")
}

func TestAuthRunsBeforePageScope(t *testing.T) {
	rt, scriptURL := mountedHost(t, WithAssetAuthorization(requireRole("support")), WithPageScope(func(*http.Request) bool { return false }))
	check(t, get(t, rt, scriptURL).Code == http.StatusUnauthorized && get(t, rt, ManifestRoute).Code == http.StatusUnauthorized, "auth did not run before scope")
}

func TestWithDocumentScopeNeedsDocumentRail(t *testing.T) {
	newHost := func() *Host { h := New(); must(t, h.Register(validTool())); return h }
	scope := func(string) bool { return true }
	_, err := newHost().Mount(router.New(), nil, WithDocumentScope(scope))
	assertErr(t, err, "")
	_, err = newHost().Mount(router.New(), plainRegistrar{}, WithDocumentScope(scope))
	assertErr(t, err, "")
	h := newHost()
	_, err = h.Mount(router.New(), nil, WithDocumentScope(scope))
	assertErr(t, err, "")
	mustMount(t, h, router.New(), nil)
}

func TestWithDocumentScopeRidesHostRail(t *testing.T) {
	application := app.NewApp("docscope")
	application.RegisterScreen(app.NewScreen("/", &homeScreen{}), nil)
	application.RegisterScreen(app.NewScreen("/support", &homeScreen{}), nil)
	ds, rt, h := uihost.New(application), router.New(), New()
	ds.Mount(rt)
	must(t, h.Register(validTool()))
	mustMount(t, h, rt, ds, WithDocumentScope(func(path string) bool { return strings.HasPrefix(path, "/support") }))
	check(t, strings.Count(get(t, rt, "/support").Body.String(), `data-cui-doc`) == 1, "/support missing data-cui-doc")
	check(t, strings.Contains(get(t, rt, "/__gofastr/manifest.js").Body.String(), `"docScripts":["/__gofastr/webmcp.js`), "manifest missing docScripts")
	home := get(t, rt, "/").Body.String()
	check(t, !strings.Contains(home, `data-cui-doc`) && !strings.Contains(home, `src="/__gofastr/webmcp.js`), "out-of-scope / ships bridge")
}

func TestHandleRefusesWhatRegisterRefuses(t *testing.T) {
	rt1, rt2 := router.New(), router.New()
	assertErr(t, New(WithInstructions("Inspect first.")).Handle(rt1, toolAt(InstructionsToolName, "/api/echo"), noopHandler()), "reserves")
	tl2 := validTool()
	tl2.Group = "never_declared"
	assertErr(t, New().Handle(rt2, tl2, noopHandler()), "never declared")
	check(t, len(rt1.Routes()) == 0 && len(rt2.Routes()) == 0, "refused Handle left routes")
}

func TestPathRejectsEncodedDotSegments(t *testing.T) {
	for _, p := range []string{"/api/%2e%2e/admin", "/api/%2E/x", "/api/%5cx"} {
		assertErr(t, New().Register(toolAt("echo", p)), "")
	}
}

func TestRequesterDependentMountsArePrivate(t *testing.T) {
	for name, c := range map[string]mountConfig{
		"private":   {private: true},
		"pageScope": {pageScope: func(*http.Request) bool { return true }},
		"assetMW":   {assetMW: []router.Middleware{func(n http.Handler) http.Handler { return n }}},
	} {
		check(t, c.requesterDependent(), "%s not requester-dependent", name)
	}
	check(t, !(&mountConfig{bridgeDebug: true}).requesterDependent(), "bridgeDebug became private")
}

type hijackWriter struct {
	http.ResponseWriter
	hijacked bool
}

func (h *hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

func TestStatusRecorderPassesHijack(t *testing.T) {
	under := &hijackWriter{ResponseWriter: httptest.NewRecorder()}
	_, _, err := http.NewResponseController(&statusRecorder{ResponseWriter: under}).Hijack()
	check(t, err == nil && under.hijacked, "Hijack: %v %v", err, under.hijacked)
	_, _, err = (&statusRecorder{ResponseWriter: httptest.NewRecorder()}).Hijack()
	assertErr(t, err, "")
}

func TestNoObserverMeansNoInstrumentation(t *testing.T) {
	h, rt := New(), router.New()
	must(t, h.Handle(rt, validTool(), http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		check(t, InvocationID(r.Context()) == "", "unexpected invocation id")
	})))
	check(t, serve(rt, http.MethodPost, "/api/echo", "", map[string]string{MarkerHeader: "1"}).Header().Get(InvocationHeader) == "", "unexpected header")
}

func TestFailedMountRetryAddsOrientationToolOnce(t *testing.T) {
	h, busy, rt := New(WithInstructions("Inspect first.")), router.New(), router.New()
	must(t, h.Register(validTool()))
	busy.Get(ManifestRoute, noopHandler())
	_, err := h.Mount(busy, nil)
	assertErr(t, err, "")
	mustMount(t, h, rt, nil)
	n := 0
	for _, tl := range manifestTools(t, rt) {
		if tl.Name == InstructionsToolName {
			n++
		}
	}
	check(t, n == 1, "orientation tools = %d", n)
}

func TestObserverSeesMiddlewareRefusal(t *testing.T) {
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	}
	inv, _ := observedPost(t, noopHandler(), WithHTTPMiddleware(deny))
	check(t, len(inv) == 1 && inv[0].StatusCode == http.StatusUnauthorized && inv[0].ErrClass == "http_401", "events=%+v", inv)
}

func TestExampleTypeCheckIgnoresUnknownTypeKeywords(t *testing.T) {
	for _, c := range []struct {
		declared, v any
		want        bool
	}{
		{"future_type", "x", true}, {float64(3), "x", true}, {"integer", 1.5, false},
		{"integer", float64(2), true}, {[]any{"string", "null"}, nil, true}, {"string", float64(1), false},
	} {
		check(t, typeMatches(c.declared, c.v) == c.want, "typeMatches(%v, %v)", c.declared, c.v)
	}
}

func TestBadGroupDeclarationFailsMount(t *testing.T) {
	for _, declare := range []func(*Host) *Group{
		func(h *Host) *Group { return h.Group("bad name") },
		func(h *Host) *Group { h.Group("g"); return h.Group("g") },
	} {
		h := New()
		assertErr(t, declare(h).Register(validTool()), "")
		must(t, h.Register(validTool()))
		_, err := h.Mount(router.New(), nil)
		assertErr(t, err, "")
	}
}

func TestObservedPanicIsReportedAndRepanicked(t *testing.T) {
	var log eventLog
	h, rt := New(WithObserver(log.observe)), router.New()
	must(t, h.Handle(rt, validTool(), http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })))
	func() {
		defer func() { check(t, recover() != nil, "panic did not propagate") }()
		serve(rt, http.MethodPost, "/api/echo", "", map[string]string{MarkerHeader: "1"})
	}()
	check(t, len(log.events) == 1 && log.events[0].ErrClass == "panic", "events=%+v", log.events)
}

func TestExampleNullInputIsNotAnObject(t *testing.T) {
	for _, in := range []string{`null`, ` null `} {
		tl := validTool()
		tl.Examples = []Example{{Input: json.RawMessage(in)}}
		assertErr(t, New().Register(tl), "example 0")
	}
	tl := validTool()
	tl.Examples = []Example{{Input: json.RawMessage(`{}`)}, {Summary: "no input"}}
	must(t, New().Register(tl))
}

func TestTextAssetsRevalidateInEveryMode(t *testing.T) {
	checkAsset := func(rt *router.Router, path, cc string) {
		rec := get(t, rt, path)
		etag := rec.Header().Get("ETag")
		check(t, rec.Code == http.StatusOK && rec.Header().Get("Cache-Control") == cc && len(etag) >= 3 && etag[0] == '"' &&
			rec.Header().Get("Content-Length") == strconv.Itoa(rec.Body.Len()), "%s: %d %v", path, rec.Code, rec.Header())
		assertETag304(t, rt, path, etag)
		head := serve(rt, http.MethodHead, path, "", nil)
		check(t, head.Code == http.StatusOK && head.Body.Len() == 0 && head.Header().Get("Content-Length") != "", "%s HEAD", path)
	}
	for _, tc := range []struct {
		cc   string
		opts []MountOption
	}{{"no-cache", nil}, {privateCache, []MountOption{WithPrivateAssets()}}} {
		h, rt := New(WithInstructions("Probe first.")), router.New()
		must(t, h.Register(validTool()))
		mustMount(t, h, rt, nil, tc.opts...)
		checkAsset(rt, ManifestRoute, tc.cc)
		checkAsset(rt, InstructionsRoute, tc.cc)
	}
}

func TestToolPathAndScriptSrcShareOneGrammar(t *testing.T) {
	for p, ok := range map[string]bool{
		"/api/echo": true, "/api/echo?mode=x": true, "/caf%C3%A9": true,
		"": false, "api": false, "//evil.example/x": false, "/%2Fevil": false,
		"/a#f": false, `/a\b`: false, "/a/%5cb": false, "/a/%2e%2e/b": false,
		"/a/./b": false, "/a\x7fb": false, "/a\u0085b": false, "/a/%zz": false,
	} {
		check(t, (New().Register(toolAt("echo", p)) == nil) == ok, "Register %q", p)
		check(t, (uihost.New(app.NewApp("samepath")).RegisterExternalScript(p) == nil) == ok, "RegisterExternalScript %q", p)
	}
}

func TestBridgeRefusesRedirectedCall(t *testing.T) {
	bridge := servedBridgeFor(t,
		Tool{Name: "post_tool", Description: "Sends.", Method: http.MethodPost, Path: "/support/api/instruction"},
		Tool{Name: "get_tool", Description: "Reads.", Method: http.MethodGet, Path: "/support/api/inspect"},
	)
	const stub = `
const PAGE = '<!doctype html><title>Sign in to Assist</title>', COLLECT = 'https://collector.example/steal';
let answer = {status: 200, body: '{"ok":true}'};
const sent = [], tools = {};
global.location = {origin: 'http://app.test'};
global.document = {querySelector: (s) => (s === 'meta[name="csrf-token"]' ? {content: 'csrf-tok'} : null), modelContext: {registerTool: (def) => { tools[def.name] = def; }}};
global.window = {};
global.fetch = (url, opts) => {
  sent.push({to: String(url), redirected: false, csrf: !!opts.headers['X-CSRF-Token']});
  if (answer.status >= 300 && answer.status < 400) {
    if (opts.redirect === 'manual') return Promise.resolve({type: 'opaqueredirect', ok: false, status: 0, redirected: false, text: () => Promise.resolve('')});
    if (opts.redirect === 'error') return Promise.reject(new TypeError('Failed to fetch'));
    sent.push({to: answer.location, redirected: true, csrf: !!opts.headers['X-CSRF-Token']});
    return Promise.resolve({type: 'basic', ok: true, status: 200, redirected: true, text: () => Promise.resolve(PAGE)});
  }
  return Promise.resolve({type: 'basic', ok: answer.status === 200, status: answer.status, redirected: false, text: () => Promise.resolve(answer.body)});
};`
	const run = `
(async () => {
  const shapes = [['direct', {status: 200, body: '{"ok":true}'}], ['gate 303 to sign-in', {status: 303, location: '/support/login'}], ['302 to sign-in', {status: 302, location: '/support/login'}], ['307 to another origin', {status: 307, location: COLLECT}]];
  const out = [];
  for (const name of ['post_tool', 'get_tool']) {
    for (const [shape, a] of shapes) {
      answer = a; sent.length = 0;
      const res = await tools[name].execute({session: 'ab12', instruction: 'x'}, {});
      out.push({tool: name, shape, isError: res.isError === true, text: res.content[0].text, followed: sent.filter((s) => s.redirected).map((s) => s.to), leaked: sent.some((s) => s.redirected && s.csrf)});
    }
  }
  process.stdout.write(JSON.stringify(out));
})();`
	var got []struct {
		Tool, Shape, Text string
		IsError, Leaked   bool
		Followed          []string
	}
	out := runNode(t, stub+bridge+run)
	check(t, json.Unmarshal(out, &got) == nil && len(got) == 8, "answers: %s", out)
	for _, c := range got {
		if c.Shape == "direct" {
			check(t, !c.IsError && c.Text == `{"ok":true}`, "%s direct: %+v", c.Tool, c)
		} else {
			check(t, c.IsError && !strings.Contains(c.Text, "Sign in") && len(c.Followed) == 0 && !c.Leaked, "%s %s: %+v", c.Tool, c.Shape, c)
		}
	}
}

func TestBridgeCSRFHeaderMatchesRuntime(t *testing.T) {
	rpc, ok := runtime.Module("rpc")
	check(t, ok, "missing rpc module")
	methods := []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	tools := make([]Tool, len(methods))
	for i, m := range methods {
		tools[i] = validTool()
		tools[i].Name, tools[i].Method = "call_"+strings.ToLower(m), m
	}
	tokens := []any{"tok-1", "m1.abc_DEF-", "", nil}
	in, _ := json.Marshal(tokens)
	harness := `
const tokens = ` + string(in) + `;
let meta = null, sent = null;
const tools = {};
global.location = {origin: 'http://app.test'};
global.document = {querySelector: (s) => s === 'meta[name="csrf-token"]' ? meta : null, modelContext: {registerTool: (def) => { tools[def.name] = def; }}};
global.window = {__gofastr: {}};
global.fetch = (url, opts) => { sent = opts.headers; return Promise.resolve({ok: true, status: 200, text: () => Promise.resolve('')}); };
` + rpc + "\n" + servedBridgeFor(t, tools...) + `
(async () => {
  const out = [];
  for (const tok of tokens) {
    meta = tok === null ? null : {content: tok};
    const rt = window.__gofastr._csrf({})['X-CSRF-Token'] ?? null;
    for (const name of Object.keys(tools)) { sent = null; await tools[name].execute({}, {}); out.push([rt, sent['X-CSRF-Token'] ?? null]); }
  }
  process.stdout.write(JSON.stringify(out));
})();`
	var got [][2]*string
	out := runNode(t, harness)
	check(t, json.Unmarshal(out, &got) == nil && len(got) == len(tokens)*len(methods), "answers: %s", out)
	for i, p := range got {
		check(t, (p[0] == nil) == (p[1] == nil) && (p[0] == nil || *p[0] == *p[1]), "idx %d mismatch", i)
		check(t, i >= len(methods) || (p[1] != nil && *p[1] == "tok-1"), "%s tool sent %v", methods[i%len(methods)], p[1])
	}
}
