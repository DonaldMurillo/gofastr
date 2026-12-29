package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func TestOwnerExtractorIsAppLocal(t *testing.T) {
	db := bannerTestDB(t)
	build := func(opts ...AppOption) *App {
		app := newSQLApp(t, db, opts...)
		cfg := titleCfgNoTS()
		cfg.Scope = &ScopeConfig{OwnerField: "user_id"}
		app.Entity("notes", cfg)
		return app
	}
	a := build(WithOwnerExtractor(handler.GetUser))
	b := build(WithOwnerExtractor(func(ctx context.Context) (any, bool) {
		_, ok := handler.GetUser(ctx)
		return "other", ok
	}), WithoutDefaultMiddleware(), WithRouter(router.New()))
	off := build(WithOwnerExtractor(handler.GetUser), WithOwnerExtractor(nil))
	mustMigrate(t, a)
	ctx := handler.SetUser(t.Context(), "1")
	ctx = owner.WithExtractor(ctx, func(context.Context) (any, bool) { return "outer", true })
	cases := []struct {
		app        *App
		own, other string
	}{{a, "alpha", "bravo"}, {b, "bravo", "alpha"}}
	for _, tc := range cases {
		created := serveReq(t, tc.app.Router(), "POST", "/notes", map[string]any{"title": tc.own}, withReqCtx(ctx))
		wantStatus(t, created, http.StatusCreated)
	}
	for _, tc := range cases {
		list := serveReq(t, tc.app.Router(), "GET", "/notes", nil, withReqCtx(ctx))
		wantStatus(t, list, http.StatusOK)
		checkContains(t, list.Body.String(), tc.own)
		checkNotContains(t, list.Body.String(), tc.other)
	}
	checkStatus(t, serveReq(t, off.Router(), "GET", "/notes", nil, withReqCtx(ctx)), http.StatusUnauthorized)
	checkStatus(t, serveReq(t, a.Router(), "GET", "/notes", nil, withReqCtx(handler.SetUser(ctx, nil))), http.StatusUnauthorized)
}

func checkProblemJSON(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) map[string]any {
	t.Helper()
	checkStatus(t, rec, wantStatus)
	checkTruef(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/problem+json"), "Content-Type %q, want application/problem+json", rec.Header().Get("Content-Type"))
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Errorf("body is not JSON: %v (%s)", err, rec.Body.String())
		return nil
	}
	status, ok := doc["status"].(float64)
	checkTruef(t, ok && int(status) == wantStatus, "problem status = %v, want %d", doc["status"], wantStatus)
	return doc
}

// A wrong method on an API route ran the UI host's 405: a themed HTML
// page, and a guest session minted on the way, while every other API
// error is JSON. Under the API namespace the 405 is now a problem
// document carrying the router's Allow; outside it the previous handler
// still answers.
func TestAPIWrongMethodIsProblemJSON(t *testing.T) {
	app := bareApp(WithConfig(AppConfig{Name: "api405"}))
	app.Router().Get("/api/things", nopHTTP)
	app.Router().Group("/api/grp").Get("/x", nopHTTP)
	app.Router().Get("/page", nopHTTP)
	app.Router().MethodNotAllowed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "gofastr-session", Value: "minted"})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Previous-405", "yes")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	a, cleanup := startApp(t, app)
	defer cleanup()
	for _, path := range []string{"/api/things", "/api/grp/x"} {
		rec := serveReq(t, a.router, http.MethodPut, path, nil)
		doc := checkProblemJSON(t, rec, http.StatusMethodNotAllowed)
		checkEq(t, rec.Header().Get("X-Previous-405"), "")
		checkEq(t, rec.Header().Get("Set-Cookie"), "")
		checkEq(t, rec.Header().Get("Allow"), "GET, HEAD")
		if doc != nil {
			checkAnyEq(t, doc["reason"], "api_method_not_allowed")
		}
	}
	checkEq(t, serveReq(t, a.router, http.MethodPut, "/page", nil).Header().Get("X-Previous-405"), "yes")
}

// The same through a real UI host, whose 405 page minted the session.
func TestAPIWrongMethodMintsNoSession(t *testing.T) {
	fwApp := NewUIHostApp(uihost.New(app.NewApp("api405host")), WithConfig(AppConfig{Name: "api405host"}))
	fwApp.Router().Get("/api/things", nopHTTP)
	a, cleanup := startApp(t, fwApp)
	defer cleanup()
	rec := serveReq(t, a.router, http.MethodPut, "/api/things", nil)
	checkProblemJSON(t, rec, http.StatusMethodNotAllowed)
	checkEq(t, rec.Header().Get("Set-Cookie"), "")
}

// The MCP mount and /openapi.json are machine surfaces outside the API
// prefix: a wrong method or an unrouted path under /mcp answered the UI
// host's HTML page and minted a guest session. Both now answer problem
// documents and mint nothing; a page outside them still reaches the host.
func TestMCPMissIsProblemJSON(t *testing.T) {
	fwApp := NewUIHostApp(uihost.New(app.NewApp("mcpmiss")), WithConfig(AppConfig{Name: "mcpmiss"}), WithMCP())
	fwApp.Router().Get("/openapi.json", nopHTTP)
	a, cleanup := startApp(t, fwApp)
	defer cleanup()
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{http.MethodPut, "/mcp", http.StatusMethodNotAllowed}, {http.MethodDelete, "/mcp", http.StatusMethodNotAllowed},
		{http.MethodOptions, "/mcp", http.StatusMethodNotAllowed}, {http.MethodGet, "/mcp/bogus", http.StatusNotFound},
		{http.MethodPost, "/openapi.json", http.StatusMethodNotAllowed},
	} {
		rec := serveReq(t, a.router, c.method, c.path, nil)
		checkProblemJSON(t, rec, c.status)
		checkEq(t, rec.Header().Get("Set-Cookie"), "")
	}
	rec := serveReq(t, a.router, http.MethodGet, "/mcpx", nil)
	checkFalsef(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/problem+json"), "GET /mcpx was claimed by the machine miss guard")
}

// apiMissApp builds a started app whose NotFound fall-through is a marker
// handler, so a test can tell EXACTLY who answered a miss: the guard
// (problem+json, no marker) or the previously installed handler (marker).
// This mirrors the real wiring (a UI host installs its NotFound before
// Start wraps it) without depending on uihost behavior.
func apiMissApp(t *testing.T, opts ...AppOption) (*App, func()) {
	t.Helper()
	app := bareApp(opts...)
	app.Router().NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Previous-NotFound", "yes")
		w.WriteHeader(http.StatusNotFound)
	}))
	return startApp(t, app)
}

// TestAPIMissAnswersProblemJSON pins the api-json-error contract: ANY
// /api-prefixed path that matches no route answers 404
// application/problem+json whose body carries "status": 404 — never the
// previous (UI host) HTML fall-through.
func TestAPIMissAnswersProblemJSON(t *testing.T) {
	a, cleanup := apiMissApp(t, WithConfig(AppConfig{Name: "apimiss"}))
	defer cleanup()
	for _, path := range []string{"/api/posts/does-not-exist", "/api/nope", "/api"} {
		rec := serveReq(t, a.router, http.MethodGet, path, nil)
		checkProblemJSON(t, rec, http.StatusNotFound)
		checkEq(t, rec.Header().Get("X-Previous-NotFound"), "")
	}
}

// TestAPIMissDelegatesOutsideNamespace pins that the guard claims ONLY the
// API namespace: a miss outside it reaches the previously installed
// NotFound handler untouched.
func TestAPIMissDelegatesOutsideNamespace(t *testing.T) {
	a, cleanup := apiMissApp(t, WithConfig(AppConfig{Name: "apimiss"}))
	defer cleanup()
	for _, path := range []string{"/definitely-not-here", "/api-guide", "/apifoo"} {
		checkEq(t, serveReq(t, a.router, http.MethodGet, path, nil).Header().Get("X-Previous-NotFound"), "yes", path)
	}
}

// TestAPIMissPrefixComesFromConfig pins that the guarded namespace resolves
// from AppConfig.APIPrefix, never a hard-coded /api: under
// WithAPIPrefix("/v1") the guard moves with the config.
func TestAPIMissPrefixComesFromConfig(t *testing.T) {
	a, cleanup := apiMissApp(t, WithConfig(AppConfig{Name: "apimiss", APIPrefix: "/v1"}))
	defer cleanup()
	checkProblemJSON(t, serveReq(t, a.router, http.MethodGet, "/v1/posts/does-not-exist", nil), http.StatusNotFound)
	wantEq(t, serveReq(t, a.router, http.MethodGet, "/api/posts/does-not-exist", nil).Header().Get("X-Previous-NotFound"), "yes")
}

// TestAPIMissDoesNotReflectHostilePathUnescaped pins the reflection guard:
// a hostile path reaches the problem document only through JSON encoding
// (encoder HTML-escaping), never as raw markup.
func TestAPIMissDoesNotReflectHostilePathUnescaped(t *testing.T) {
	a, cleanup := apiMissApp(t, WithConfig(AppConfig{Name: "apimiss"}))
	defer cleanup()
	rec := serveReq(t, a.router, http.MethodGet, "/api/<script>alert(1)</script>", nil)
	wantStatus(t, rec, http.StatusNotFound)
	wantNotContains(t, rec.Body.String(), "<script>")
	_ = decodeJSON[map[string]any](t, rec)
}

func TestLeakEndpointRequiresAuth(t *testing.T) {
	rec := serveReq(t, debugApp().router, http.MethodGet, "/.debug/goroutineleak", nil)
	wantStatus(t, rec, http.StatusUnauthorized)
	wantContains(t, rec.Header().Get("Cache-Control"), "no-store")
}

func TestLeakEndpointServesProfile(t *testing.T) {
	rec := serveReq(t, debugApp().router, http.MethodGet, "/.debug/goroutineleak", nil,
		withCtx(func(ctx context.Context) context.Context {
			return handler.SetUser(ctx, debugRoleUser{roles: []string{"admin"}})
		}))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "goroutineleak")
}

func TestLeakToolReportsHealthyZero(t *testing.T) {
	out, err := NewApp().toolGoroutineLeaks(t.Context(), nil)
	mustf(t, err, "toolGoroutineLeaks")
	m, ok := out.(map[string]any)
	wantTruef(t, ok, "tool returned %T, want map", out)
	_, okInt := m["count"].(int)
	wantTruef(t, okInt, "count is %T, want int", m["count"])
	_, okStr := m["stacks"].(string)
	wantTruef(t, okStr, "stacks is %T, want string", m["stacks"])
}

// A full app start/serve/stop cycle must not abandon workers. Leaked
// goroutines never un-leak, so the profile count must not grow across
// the cycle — the assertion that keeps SSE/outbox/battery teardown
// honest as the framework evolves.
func TestAppCycleLeaksNoGoroutines(t *testing.T) {
	before := goroutineLeakCount()
	if before < 0 {
		t.Skip("goroutineleak profile unavailable")
	}
	addr, stop := startOnRandomPort(t, NewApp())
	getCode(t, addr, "/healthz")
	stop()
	after := goroutineLeakCount()
	wantFalsef(t, after > before, "app cycle leaked %d goroutine(s): before=%d after=%d", after-before, before, after)
}

func setupWorktreeIsolation(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	gitdir := filepath.Join(t.TempDir(), ".git", "worktrees", "feature")
	must(t, os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644))
	t.Chdir(dir)
	for _, k := range []string{"GOFASTR_ISOLATION", "GOFASTR_ISOLATION_APPLIED", "GOFASTR_ISOLATION_ID", "GOFASTR_ISOLATION_REWRITE", "PORT"} {
		t.Setenv(k, "")
	}
}

func loggedBareApp() (*App, *bytes.Buffer) {
	logs, logger := newTextLogger()
	app := bareApp(WithLogger(logger))
	app.startupOutput = &bytes.Buffer{}
	return app, logs
}

// Pins #268: worktree isolation remapping an explicitly-assigned listen
// address is documented behavior, but doing it SILENTLY is
// configuration accepted-but-not-honored — anything polling the
// requested port hangs to its deadline. Start must scream with both
// addresses and the kill switch.
func TestStartWarnsWhenIsolationRemapsAddr(t *testing.T) {
	setupWorktreeIsolation(t)
	app, logs := loggedBareApp()
	bound, done := startAddrForTest(t, app, "127.0.0.1:8080")
	defer stopForTest(t, app, done)
	for _, want := range []string{"isolation remapped the listen address", "127.0.0.1:8080", "GOFASTR_ISOLATION=off"} {
		checkContains(t, logs.String(), want)
	}
	checkFalsef(t, bound == "127.0.0.1:8080", "expected isolation to remap away from 127.0.0.1:8080, bound %s", bound)
}

// The warn must be gated on isolation being ACTIVE: Addr also
// normalizes a bare port ("0" → ":0") when isolation is off, and that
// spelling change is not a remap (PR #274 review finding).
func TestStartDoesNotWarnWithoutIsolation(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "off")
	app, logs := loggedBareApp()
	_, done := startAddrForTest(t, app, "0") // bare port: normalized to ":0", not remapped
	defer stopForTest(t, app, done)
	checkNotContains(t, logs.String(), "isolation remapped")
}

// isolation.ListenAddr's doc says to pass its result to Start, which
// resolves isolation again. Start must bind that address, not remap the
// already-mapped port a second time.
func TestStartKeepsListenAddrResult(t *testing.T) {
	setupWorktreeIsolation(t)
	addr, err := isolation.ListenAddr(".", "127.0.0.1:8080")
	must(t, err)
	wantFalse(t, addr == "127.0.0.1:8080", "ListenAddr did not remap in a linked worktree")
	app := quietServeApp()
	bound, done := startAddrForTest(t, app, addr)
	defer stopForTest(t, app, done)
	checkEq(t, bound, addr)
}

func TestPrepareTreatsUnknownBindAsExposed(t *testing.T) {
	setDevMCPEnv(t)
	app := NewApp()
	mustInit(t, app)
	wantTrue(t, app.MCP.HasTool("app_module_disable"), "premise: dev tool missing before Prepare")
	_, err := app.Prepare(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Shutdown(t.Context()) }()
	checkFalse(t, app.MCP.HasTool("app_module_disable"), "embedded server has no loopback guarantee")
}

// TestDevMCPRefusesNonLoopbackBind pins that `gofastr dev` cannot expose
// its MUTATING MCP surface to the network.
//
// Attack: dev mode implies mount + introspection + the control tools,
// with no auth in front of them, and pins the transport to a loopback
// *Host header*. That pin stops DNS rebinding, a browser cannot forge
// Host, but it is a browser control, not a network control: any TCP
// client sets Host freely. Proof from the audit: an honest LAN Host got
// 403, `Host: localhost` got a full tools/list plus app_module_disable
// reaching its handler. `gofastr dev --addr 0.0.0.0:8080` on a shared
// network is therefore a remote, unauthenticated control plane.
//
// The Host pin has to be paired with a check on the BIND. The property:
// dev-implied control tools are registered only when the listener is
// loopback.
func TestDevMCPRefusesNonLoopbackBind(t *testing.T) {
	for _, addr := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080", "127.0.0.1:0"} {
		checkTruef(t, bindIsLoopback(addr), "bind %q is loopback but was classified as exposed", addr)
	}
	for _, addr := range []string{"0.0.0.0:8080", "192.168.1.20:8080", "[::]:8080", "10.0.0.5:8080", "example.internal:8080", ":8080", "8080", "", ":http"} {
		checkFalsef(t, bindIsLoopback(addr), "SECURITY: [exposure] bind %q was classified as loopback", addr)
	}
}

// The escape hatch must exist, be explicit, and be visible.
func TestDevMCPExposeOptInIsExplicit(t *testing.T) {
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
	checkFalse(t, devMCPExposeAllowed(), "SECURITY: [exposure] exposing the dev MCP is allowed by default")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	checkTrue(t, devMCPExposeAllowed(), "GOFASTR_DEV_MCP_EXPOSE=1 did not enable the documented escape hatch")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "0")
	checkFalse(t, devMCPExposeAllowed(), "GOFASTR_DEV_MCP_EXPOSE=0 must not enable the escape hatch")
}

// The refusal has to be loud: a silently-disabled tool set looks like a
// framework bug to whoever is debugging why their agent can't connect.
func TestDevMCPRefusalMessageNamesTheFix(t *testing.T) {
	msg := devMCPExposureWarning("0.0.0.0:8080")
	for _, want := range []string{"0.0.0.0:8080", "GOFASTR_DEV_MCP_EXPOSE", "loopback"} {
		checkContains(t, msg, want)
	}
}

// TestControlToolsGatedInProduction pins that the MUTATING MCP control
// tools require an authenticated caller when they were opted into
// explicitly (WithMCPControl), i.e. on a production /mcp.
//
// mcp.Gated and auth.MCPUser/MCPRole exist but had zero production call
// sites: every shipped tool was ungated. For the read-only introspection
// tools that is a documented posture; for app_module_enable /
// app_module_disable, which change what the running app serves, it
// means a reachable /mcp is a control plane for whoever finds it.
//
// The dev loop is exempt: `gofastr dev` implies these tools with no auth
// configured at all, and its exposure is bounded by the loopback bind
// check instead (TestDevMCPRefusesNonLoopbackBind).
func TestControlToolsGatedInProduction(t *testing.T) {
	t.Run("explicit opt-in is gated", func(t *testing.T) {
		gate := controlToolGate(false, nil)
		wantFalse(t, gate == nil, "SECURITY: [authz] WithMCPControl registers the mutating tools with no gate")
		checkErr(t, gate(context.Background()), "SECURITY: [authz] control-tool gate admitted anonymous caller")
		wantNoErrf(t, gate(handler.SetUser(context.Background(), debugRoleUser{roles: []string{"admin"}})), "control-tool gate refused admin")
	})
	t.Run("dev-implied is ungated", func(t *testing.T) {
		if gate := controlToolGate(true, nil); gate != nil {
			wantNoErrf(t, gate(context.Background()), "dev loop must reach its own control tools without auth")
		}
	})
}

func devImpliedApp() *App {
	a := NewApp()
	a.mcpControl, a.mcpControlDevImplied = true, true
	return a
}

// guardDevMCPBind is the piece that actually withdraws the tools, and
// the classifier tests above only exercise its inputs. This drives the
// method: an exposed bind drops the dev-implied opt-in, a loopback bind
// keeps it, the documented env escape hatch restores it, and an
// EXPLICIT WithMCPControl is never touched, that is a deliberate
// production choice with its own gate, not the dev loop's convenience.
func TestGuardDevMCPBindWithdrawsOnlyDevImplied(t *testing.T) {
	a := devImpliedApp()
	a.guardDevMCPBind("0.0.0.0:8080", "tcp")
	checkFalse(t, a.mcpControl, "SECURITY: [exposure] dev-implied control tools survived non-loopback bind")
	a = devImpliedApp()
	a.guardDevMCPBind("localhost:8080", "tcp")
	checkTrue(t, a.mcpControl, "loopback bind must keep dev loop control tools")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	a = devImpliedApp()
	a.guardDevMCPBind("0.0.0.0:8080", "tcp")
	checkTrue(t, a.mcpControl, "escape hatch did not restore control tools")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
	explicit := NewApp(WithMCPControl())
	explicit.guardDevMCPBind("0.0.0.0:8080", "tcp")
	checkTrue(t, explicit.mcpControl, "explicit WithMCPControl was withdrawn by dev bind check")
}

func setDevMCPEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GOFASTR_DOTENV", "off")
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV_MCP", "")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
}

func callLiveMCP(t *testing.T, base string, id int, method, params string) mcp.Response {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, id, method, params)
	req, err := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(body))
	mustf(t, err, "request")
	req.Header.Set("Content-Type", "application/json")
	req.Host = "localhost" // forged pin-pass: a direct TCP client sets Host freely
	resp, err := http.DefaultClient.Do(req)
	mustf(t, err, "POST /mcp")
	defer resp.Body.Close()
	wantEq(t, resp.StatusCode, http.StatusOK)
	var out mcp.Response
	mustf(t, json.NewDecoder(resp.Body).Decode(&out), "decode response")
	return out
}

// TestDevMCPRefusesExposedStartLive pins the same property as the
// classifier and guard tests above, but end-to-end over a real listener:
// an exposed (non-loopback) dev Start must not serve the dev-implied
// control tools to a client that forges the loopback Host header. The
// transport's Host pin is a browser control, not a network control
// (core/mcp/transport.go documents exactly this gap), so the BIND is the
// only real boundary — and it has to hold on the live path, not just at
// bindIsLoopback and the a.mcpControl flag.
//
// The second case drives the documented pre-Start InitPlugins shape
// (its doc comment blesses the manual call, and TestHarness uses it):
// registerControlTools runs there gated only by a.mcpControl, and
// mcp.Server has no unregister API, so guardDevMCPBind's later flag
// flip cannot withdraw tools that already registered.
func TestDevMCPRefusesExposedStartLive(t *testing.T) {
	run := func(t *testing.T, earlyInitPlugins bool) {
		t.Helper()
		setDevMCPEnv(t)
		app := NewApp()
		if earlyInitPlugins {
			mustInit(t, app)
		}
		addr, started := startAddrForTest(t, app, "0.0.0.0:0")
		defer stopForTest(t, app, started)
		_, port, err := net.SplitHostPort(addr)
		mustf(t, err, "ready addr %q", addr)
		base := "http://127.0.0.1:" + port
		listed := unmarshalJSON[struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}](t, mustMarshalJSON(t, callLiveMCP(t, base, 1, "tools/list", `{}`).Result))
		for _, tl := range listed.Tools {
			checkFalsef(t, strings.HasPrefix(tl.Name, "app_module_"), "SECURITY: [exposure] anonymous tools/list on exposed dev bind disclosed %q", tl.Name)
		}
		if res := callLiveMCP(t, base, 2, "tools/call", `{"name":"app_module_disable","arguments":{"name":"no-such-module"}}`); res.Error != nil {
			checkNotContains(t, res.Error.Message, "not registered")
		}
	}
	t.Run("standard start order", func(t *testing.T) { run(t, false) })
	t.Run("InitPlugins before Start", func(t *testing.T) { run(t, true) })
}

// Start("") binds ":http", every interface. The guard has to judge that
// bind, not the empty string it was handed. Port 80 may be free, taken, or
// privileged on the machine running this, so the test accepts either a
// served start or a refused bind; the guard runs before the listener in
// both, and the control tools registered by a pre-Start InitPlugins must be
// gone either way.
func TestDevMCPStartEmptyAddrIsExposed(t *testing.T) {
	setDevMCPEnv(t)
	t.Setenv("GOFASTR_ISOLATION", "off")
	app := NewApp()
	mustInit(t, app)
	wantTrue(t, app.MCP.HasTool("app_module_disable"), "premise: dev mode did not register app_module_disable before Start")
	ready := make(chan struct{}, 1)
	app.OnReady(func(string) { ready <- struct{}{} })
	started := runAsync(func() error { return app.Start("") })
	select {
	case <-ready:
		stopForTest(t, app, started)
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("Start(\"\") neither served nor failed")
	}
	checkFalse(t, app.MCP.HasTool("app_module_disable"), "SECURITY: [exposure] Start(\"\") kept the dev MCP control tools")
}

// TestMCPRequireUserRefusesEmbedGrant pins requireMCPUser's second
// refusal. An embed grant resolves to the same context user a session
// does, so an identity check alone would let a credential that lives in
// a third party's page — readable by anyone with devtools — drive every
// gated tool, the control tools included. The refusal is implemented
// (mcp_control.go) but had no pin.
func TestMCPRequireUserRefusesEmbedGrant(t *testing.T) {
	plain := handler.SetUser(context.Background(), struct{ ID string }{ID: "page-user"})
	wantErrIs(t, MCPRequireUser()(fembed.WithGrant(plain, fembed.Grant{})), errEmbedNotAllowed)
	mustf(t, MCPRequireUser()(plain), "first-party authenticated caller refused")
}

// warnUnresolvableRelations is a boot diagnostic, so its value is that
// it fires on the shape it exists for and stays quiet otherwise, a
// warning on every healthy boot is a warning nobody reads.
func TestWarnUnresolvableRelationsIsSelective(t *testing.T) {
	buf, logger := warnBuffer()
	app := NewApp(WithLogger(logger))
	app.Entity("ur_posts", EntityConfig{Table: "ur_posts", Fields: titleCfg().Fields, Relations: []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "ur_users", ForeignKey: []string{"author_id"}}}}.WithTimestamps(false))
	app.warnUnresolvableRelations()
	checkContains(t, buf.String(), "ur_users")
	buf.Reset()
	ok := NewApp(WithLogger(logger))
	ok.Entity("nt_users", EntityConfig{Table: "nt_users", Fields: []schema.Field{{Name: "name", Type: schema.String}}}.WithTimestamps(false))
	ok.Entity("nt_posts", EntityConfig{Table: "nt_posts", Fields: titleCfg().Fields, Relations: []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "nt_users", ForeignKey: []string{"author_id"}}}}.WithTimestamps(false))
	ok.warnUnresolvableRelations()
	checkNotContains(t, buf.String(), "relation target")
}

// blockedCloseQueue satisfies the schedulerStartStop interface AddQueue
// takes; Close blocks until released, the deterministic stand-in for a
// DBQueue.Close joining a worker whose job handler ignores its already-
// cancelled context.
type blockedCloseQueue struct{ release chan struct{} }

func (b *blockedCloseQueue) Start(context.Context) {}
func (b *blockedCloseQueue) Close() error          { <-b.release; return nil }

// Property: every background-work join App wires must honor the shutdown
// deadline. The HTTP server got a force-close for it (Shutdown calls
// srv.Close past the deadline), and AddCron drains through StopContext
// with the explicit comment "a job that ignores its context can't hang
// SIGTERM forever". AddQueue wires q.Close() through OnStop, whose drainer
// adapter ignores the ctx entirely, so a queue whose Close blocks hangs
// App.Shutdown past any deadline — the same hazard, unfixed on the third
// background-work surface.
func TestAddQueueDrainHonorsShutdownDeadline(t *testing.T) {
	app := bareApp()
	block := make(chan struct{})
	defer close(block)
	app.AddQueue(&blockedCloseQueue{release: block})
	_ = waitDone(t, runAsync(func() error { return shutdownWithTimeout(app, 100*time.Millisecond) }), 5*time.Second, "SECURITY: [lifecycle] App.Shutdown")
}

// liveReloadStatus opens the livereload stream on a's router with an
// already-cancelled context, so a live stream writes its ready event and
// returns at once.
func liveReloadStatus(t *testing.T, a *App) (int, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := serveReq(t, a.router, http.MethodGet, "/__livereload", nil, withReqCtx(ctx))
	return rec.Code, rec.Body.String()
}

// /__livereload parks a goroutine per EventSource with no seat and no
// cap. On a non-loopback dev bind any LAN peer could open as many as it
// liked, so Start withdraws it there, the way it withdraws the dev MCP.
func TestLiveReloadOffOnExposedBind(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV_LIVERELOAD", "")
	t.Setenv(dev.LiveReloadExposeEnv, "")
	probe := func(addr string) (int, string) {
		a := bareApp()
		a.guardDevLiveReloadBind(addr, "tcp")
		return liveReloadStatus(t, a)
	}
	code, body := probe("localhost:8080")
	wantEq(t, code, http.StatusOK)
	wantContains(t, body, "ready")
	code, _ = probe("0.0.0.0:8080")
	wantEq(t, code, http.StatusNotFound)
	t.Setenv(dev.LiveReloadExposeEnv, "1")
	code, _ = probe("0.0.0.0:8080")
	wantEq(t, code, http.StatusOK)
}

// A host that served its own /__livereload kept it on an exposed bind,
// and Start still logged "livereload is off". The warning says the
// host's stream stays on, and the route keeps answering.
func TestExposedBindWarnsHostStream(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "")
	t.Setenv(dev.LiveReloadExposeEnv, "")
	logs, logger := newTextLogger()
	a := bareApp(WithLogger(logger))
	a.router.Get(dev.LiveReloadStreamURL, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	dev.RegisterLiveReload(a.router)
	a.guardDevLiveReloadBind("0.0.0.0:8080", "tcp")
	code, _ := liveReloadStatus(t, a)
	wantEq(t, code, http.StatusTeapot)
	wantNotContains(t, logs.String(), "livereload is off")
	wantContains(t, logs.String(), "stays on")
}

// The dev guards judge a caller-supplied listener by its network: an
// in-process listener is local (only this process reaches it), a TCP one
// by its host, and a unix socket is exposed even when its path reads
// like a loopback host:port.
func TestDevGuardsJudgeTheNetwork(t *testing.T) {
	setDevMCPEnv(t)
	t.Setenv("GOFASTR_DEV_LIVERELOAD", "")
	t.Setenv(dev.LiveReloadExposeEnv, "")
	for _, c := range []struct {
		addr, network string
		local         bool
	}{
		{"memory", "memory", true}, {"pipe", "pipe", true}, {"127.0.0.1:8080", "tcp", true},
		{"0.0.0.0:8080", "tcp", false}, {"127.0.0.1:8080", "unix", false}, {"/run/app.sock", "unix", false},
	} {
		mcp := devImpliedApp()
		mcp.guardDevMCPBind(c.addr, c.network)
		checkEq(t, mcp.mcpControl, c.local, c.network+" "+c.addr)
		lr := bareApp()
		lr.guardDevLiveReloadBind(c.addr, c.network)
		code, _ := liveReloadStatus(t, lr)
		checkEq(t, code == http.StatusOK, c.local, c.network+" "+c.addr+" livereload")
	}
}

func TestDevMCPExposeAcceptsRemoteHost(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV_MCP", "")
	for _, expose := range []string{"", "1"} {
		t.Setenv("GOFASTR_DEV_MCP_EXPOSE", expose)
		for _, addr := range []string{"0.0.0.0:8080", "127.0.0.1:8080"} {
			app := NewApp()
			app.guardDevMCPBind(addr, "tcp")
			mustInit(t, app)
			want := http.StatusForbidden
			if expose == "1" && addr == "0.0.0.0:8080" {
				want = http.StatusOK
			}
			for _, host := range []string{"192.168.50.10:8080", "dev.example.test:8080"} {
				checkStatus(t, serveReq(t, app.MCP, http.MethodPost, "http://"+host+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, withJSON()), want)
			}
		}
	}
}

func devIntrospectionTools(a *App) []string {
	var out []string
	for _, tl := range a.MCP.ListTools() {
		if strings.HasPrefix(tl.Name, "app_") || strings.HasPrefix(tl.Name, "contracts_") {
			out = append(out, tl.Name)
		}
	}
	return out
}

func TestDevIntrospectionWithdrawnOnExposed(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV_MCP", "")
	devApp := func(t *testing.T, guardFirst bool, addr string) *App {
		t.Helper()
		a := NewApp()
		if guardFirst {
			a.guardDevMCPBind(addr, "tcp")
		}
		mustInit(t, a)
		if !guardFirst {
			a.guardDevMCPBind(addr, "tcp")
		}
		return a
	}
	introspection := []string{"app_routes", "contracts_list", "contracts_explain", "contracts_capabilities"}
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
	for _, guardFirst := range []bool{true, false} {
		checkEq(t, len(devIntrospectionTools(devApp(t, guardFirst, "0.0.0.0:8080"))), 0)
	}
	loop := devIntrospectionTools(devApp(t, false, "localhost:8080"))
	checkTruef(t, hasAll(loop, introspection...) && hasAll(loop, "app_config", "contracts_verify", "contracts_fix"), "loopback dev bind lost introspection tools: %v", loop)
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "1")
	got := devIntrospectionTools(devApp(t, false, "0.0.0.0:8080"))
	checkTruef(t, hasAll(got, introspection...) && hasAll(got, "contracts_verify"), "GOFASTR_DEV_MCP_EXPOSE=1 lost introspection tools: %v", got)
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
	t.Setenv("GOFASTR_DEV", "0")
	explicit := NewApp(WithMCPIntrospection())
	mustInit(t, explicit)
	explicit.guardDevMCPBind("0.0.0.0:8080", "tcp")
	checkTruef(t, hasAll(devIntrospectionTools(explicit), introspection...), "explicit WithMCPIntrospection withdrawn by dev bind guard")
}

func hasAll(have []string, want ...string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

func TestDiscoveryAnswersEncodeFailure(t *testing.T) {
	for _, value := range []any{math.NaN(), json.RawMessage(`{broken`)} {
		app := NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"bad": value}}}))
		w := serveReq(t, http.HandlerFunc(app.handleWebBotAuthDirectory), http.MethodGet, "/.well-known/http-message-signatures-directory", nil, withHeader("Accept", "application/json"))
		wantStatus(t, w, http.StatusInternalServerError)
		wantFalse(t, w.Body.Len() == 0, "want a nonempty 500 response")
	}
}

func TestBrokerQueryRejectsUnencodableRows(t *testing.T) {
	for _, value := range []any{math.NaN(), map[string]any{"data": math.NaN()}} {
		wantErr(t, err2(mapQueryResult(value)), "want an encoding error")
	}
}

func pingEnvelopeHandler() http.Handler {
	type pingIn struct {
		Name string `json:"name"`
	}
	return handler.HandlerAdapter(func(_ context.Context, in pingIn) (map[string]any, error) {
		switch in.Name {
		case "phrased":
			return nil, handler.Fail(http.StatusConflict, i18n.StatusPhrase(http.StatusConflict))
		case "own":
			return nil, handler.Errorf(http.StatusTeapot, "short and stout")
		case "fields":
			return nil, handler.ValidationError(map[string][]schema.Violation{"name": {{Reason: schema.ReasonRequired}}})
		}
		return map[string]any{"ok": true}, nil
	})
}

func assertErrorEnvelope(t *testing.T, resp *TestResponse, wantStatus int, wantReason string) map[string]any {
	t.Helper()
	wantTruef(t, resp.Status() == wantStatus, "status %d, want %d: %s", resp.Status(), wantStatus, resp.Body())
	body := unmarshalJSON[map[string]any](t, []byte(resp.Body()))
	msg, ok := body["error"].(string)
	checkTruef(t, ok && msg != "", `"error" = %#v: %s`, body["error"], resp.Body())
	code, ok := body["code"].(float64)
	checkTruef(t, ok && int(code) == wantStatus, `"code" = %#v, want %d`, body["code"], wantStatus)
	s, ok := body["success"].(bool)
	checkTruef(t, ok && !s, `"success" = %#v, want false`, body["success"])
	gotReason, _ := body["reason"].(string)
	checkEq(t, gotReason, wantReason)
	checkNoMapKey(t, body, "message")
	return body
}

// Every route answers a refusal in one envelope (issue #652): the CRUD
// routes' flat {"error": "<text>", "code", "reason", "fields",
// "field_reasons", "success": false}. A declared endpoint's gate, a
// typed handler's error and its bind and body-cap refusals went out
// through core/handler.WriteError, which nested code, reason and message
// under "error", so a client parsing one shape read "[object Object]"
// or nothing at all from the other.
func TestErrorEnvelope_OneShapeOnEveryRoute(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db))
		app.Entity("people", EntityConfig{Table: "people", Fields: []schema.Field{{Name: "email", Type: schema.String, Required: true, Unique: true}}, Endpoints: []entity.Endpoint{{Method: "POST", Path: "ping", Handler: pingEnvelopeHandler()}}})
		mustAutoMigrate(t, db, app)
		t.Cleanup(covStartAndStop(t, app))
		ta, anon := harnessAs(t, app, "u1"), TestHarness(t, app)
		ta.Post("/people", map[string]any{"email": "a@x.test"}).AssertStatus(t, http.StatusCreated)
		jsonReq := func(h *TestApp, path, body string) *TestResponse {
			return h.Request(http.MethodPost, path, strings.NewReader(body)).WithHeader("Content-Type", "application/json").Execute()
		}
		huge := strings.Repeat("a", 2<<20)
		for _, c := range []struct {
			name       string
			resp       *TestResponse
			status     int
			reason     string
			wantFields bool
		}{
			{"crud 404", ta.Get("/people/00000000-0000-0000-0000-000000000000"), 404, "not_found", false},
			{"crud 409", ta.Post("/people", map[string]any{"email": "a@x.test"}), 409, "conflict", true},
			{"crud validation 400", ta.Post("/people", map[string]any{}), 400, "validation_failed", true},
			{"crud body cap 413", jsonReq(ta, "/people", `{"email":"`+huge+`"}`), 413, "body_too_large", false},
			{"endpoint gate 401", jsonReq(anon, "/people/ping", `{}`), 401, "authentication_required", false},
			{"endpoint cross-site 403", ta.Request(http.MethodPost, "/people/ping", strings.NewReader("x")).WithHeader("Content-Type", "text/plain").WithHeader("Sec-Fetch-Site", "cross-site").Execute(), 403, "cross_site", false},
			{"custom endpoint handler.Fail", jsonReq(ta, "/people/ping", `{"name":"phrased"}`), 409, "conflict", false},
			{"custom endpoint handler.Errorf", jsonReq(ta, "/people/ping", `{"name":"own"}`), 418, "", false},
			{"custom endpoint validation 400", jsonReq(ta, "/people/ping", `{"name":"fields"}`), 400, "validation_failed", true},
			{"custom endpoint bind 400", jsonReq(ta, "/people/ping", `{"name":`), 400, "invalid_json", false},
			{"custom endpoint body cap 413", jsonReq(ta, "/people/ping", `{"name":"`+huge+`"}`), 413, "body_too_large", false},
		} {
			t.Run(c.name, func(t *testing.T) {
				body := assertErrorEnvelope(t, c.resp, c.status, c.reason)
				if c.wantFields {
					f, ok := body["fields"].(map[string]any)
					checkTruef(t, ok && len(f) > 0, `"fields" = %#v: %s`, body["fields"], c.resp.Body())
				}
			})
		}
	})
}

type panickingProbeBackend struct{ fakeBackend }

func (*panickingProbeBackend) Wrap(*exec.Cmd, SandboxOpts) error { panic("backend wrap failed") }

func TestProbePanicRefusesSandbox(t *testing.T) {
	runner, err := NewSandboxRunner(&panickingProbeBackend{fakeBackend: fakeBackend{name: "panic", available: true}}, SandboxOpts{})
	var refusal *SandboxConformanceError
	wantFalsef(t, runner != nil || !errors.As(err, &refusal), "runner = %v, error = %v, want conformance refusal", runner, err)
	wantEq(t, len(refusal.Report.Results), len(allProbes))
	for _, result := range refusal.Report.Results {
		checkEq(t, result.Status, ProbeStatusUnreachable)
		checkContains(t, result.Detail, "panic: backend wrap failed")
	}
}

func noContentHTTP(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

func TestWithResourceIsolationRefusesCrossOriginSubresources(t *testing.T) {
	app := NewApp(WithResourceIsolation(func(r *http.Request) bool { return r.URL.Path == "/callback" }))
	for _, p := range []string{"/app.js", "/callback", fembed.LoaderPath} {
		app.Router().HandleFunc("GET", p, noContentHTTP)
	}
	app, cleanup := startApp(t, app)
	defer cleanup()
	for _, tc := range []struct {
		name, path, site string
		want             int
	}{
		{"cross-site script refused", "/app.js", "cross-site", http.StatusForbidden},
		{"same-site sibling refused", "/app.js", "same-site", http.StatusForbidden},
		{"same-origin passes", "/app.js", "same-origin", http.StatusNoContent},
		{"allow hook admits", "/callback", "cross-site", http.StatusNoContent},
		{"embed loader admitted", fembed.LoaderPath, "cross-site", http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := serveReq(t, app.router, http.MethodGet, tc.path, nil, withHeader("Sec-Fetch-Site", tc.site), withHeader("Sec-Fetch-Mode", "no-cors"), withHeader("Sec-Fetch-Dest", "script"))
			wantStatus(t, w, tc.want)
			wantFalse(t, w.Header().Get("Content-Security-Policy") == "", "isolation must run inside SecurityHeaders")
		})
	}
}

func TestResourceIsolationIsOffByDefault(t *testing.T) {
	app := NewApp()
	app.Router().HandleFunc("GET", "/app.js", noContentHTTP)
	app, cleanup := startApp(t, app)
	defer cleanup()
	wantStatus(t, serveReq(t, app.router, http.MethodGet, "/app.js", nil, withHeader("Sec-Fetch-Site", "cross-site"), withHeader("Sec-Fetch-Mode", "no-cors")), http.StatusNoContent)
}

func TestWithResourceIsolationPanicsWithoutDefaults(t *testing.T) {
	mustPanic(t, func() { _, cleanup := startApp(t, bareApp(WithResourceIsolation(nil))); cleanup() })
}

type portabilityScreen struct{}

func (portabilityScreen) Render() render.HTML {
	return render.HTML("<html><head><title>Home</title></head><body><h1>Home</h1></body></html>")
}

func newReplica(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	return mountSite("replica", func(s *app.App) { s.RegisterScreen(app.NewScreen("/", &portabilityScreen{}).WithTitle("Home"), nil) }, opts...)
}

func withCookies(cookies []*http.Cookie) reqOpt {
	return func(r *http.Request) {
		for _, c := range cookies {
			r.AddCookie(c)
		}
	}
}

// TestSessionPortableAcrossReplicas is the #112 acceptance test at the
// HTTP layer: a session cookie minted by replica A is accepted by
// replica B when both share the app secret, no shared state, no sticky
// routing.
func TestSessionPortableAcrossReplicas(t *testing.T) {
	secret := strings.Repeat("s", 32)
	replicaA, replicaB := newReplica(t, WithSecret(secret)), newReplica(t, WithSecret(secret))
	cookies := serveReq(t, replicaA.Router(), http.MethodGet, "/", nil).Result().Cookies()
	wantFalse(t, len(cookies) == 0, "replica A set no session cookie")
	wantStatus(t, serveReq(t, replicaB.Router(), http.MethodGet, "/__gofastr/actions.js", nil, withCookies(cookies)), http.StatusOK)
	replicaC := newReplica(t, WithSecret(strings.Repeat("c", 32)))
	wantStatus(t, serveReq(t, replicaC.Router(), http.MethodGet, "/__gofastr/actions.js", nil, withCookies(cookies)), http.StatusUnauthorized)
}

func TestMountFanoutWithoutSecretPanics(t *testing.T) {
	mustPanicContains(t, "GOFASTR_SECRET", func() { newReplica(t, WithFanout(fanout.NewInProcess())) })
}

func TestMountFanoutWithSecretBoots(t *testing.T) {
	newReplica(t, WithFanout(fanout.NewInProcess()), WithSecret(strings.Repeat("s", 32)))
}

// AppConfig.TrustedProxies reaches a mounted uihost that sets no
// uihost.WithTrustedProxies: the agent card and the page Link header take
// https from the X-Forwarded-Proto a listed proxy sends, and http when any
// other peer sends it.
func TestAppProxiesReachUIHost(t *testing.T) {
	on := true
	site := app.NewApp("proxied")
	site.RegisterScreen(app.NewScreen("/", &isAgenticScreen{}).WithTitle("Home"), nil)
	host := uihost.New(site, uihost.WithAgentReady(uihost.AgentReadyConfig{Title: "Proxied", AgentCard: &uihost.AgentCardConfig{Name: "Proxied", MCPEndpoint: "/mcp"}, LinkHeaders: &on}))
	started, cleanup := startApp(t, NewUIHostApp(host, WithConfig(AppConfig{Name: "proxied", TrustedProxies: []string{"10.0.0.0/8"}}), WithSecret("proxied-test-secret-with-32-bytes!!")))
	defer cleanup()
	for _, c := range []struct{ remote, want string }{{"10.1.2.3:4444", "https://app.example.com"}, {"203.0.113.9:4444", "http://app.example.com"}} {
		proxyOpt := func(r *http.Request) {
			r.Host = "app.example.com"
			r.Header.Set("X-Forwarded-Proto", "https")
			r.RemoteAddr = c.remote
		}
		checkContains(t, serveReq(t, started.router, http.MethodGet, "/.well-known/agent-card.json", nil, proxyOpt).Body.String(), `"`+c.want+`/mcp"`)
		home := serveReq(t, started.router, http.MethodGet, "/", nil, proxyOpt)
		checkContains(t, home.Header().Get("Link"), "<"+c.want+"/.well-known/agent-card.json>")
		checkEq(t, home.Header().Get("Strict-Transport-Security") != "", strings.HasPrefix(c.want, "https://"), c.remote+" HSTS")
	}
}

// Every setting that lists trusted proxies refuses an entry that is no IP
// or CIDR when it is built, so a typo cannot leave one surface trusting
// nothing while another falls back to the App's list (or, for the limiter,
// trusting every peer's X-Forwarded-For).
func TestTrustedProxiesTypoPanicsAtConstruction(t *testing.T) {
	typo := []string{"10.0.0.0/8", "proxy.internal"}
	keyByPath := func(r *http.Request) string { return r.URL.Path }
	for _, tc := range []struct {
		name, setting string
		build         func()
	}{
		{"AppConfig", "framework: AppConfig.TrustedProxies", func() { NewApp(WithConfig(AppConfig{TrustedProxies: typo})) }},
		{"uihost", "uihost: WithTrustedProxies", func() { uihost.New(app.NewApp("p"), uihost.WithTrustedProxies(typo...)) }},
		{"island", "island: WithTrustedProxies", func() { island.NewManager(island.WithTrustedProxies(typo...)) }},
		{"SecurityHeaders", "middleware: SecurityHeadersConfig.TrustedProxies", func() { middleware.SecurityHeaders(middleware.SecurityHeadersConfig{TrustedProxies: typo}) }},
		{"CSRF", "middleware: CSRFConfig.TrustedProxies", func() { middleware.CSRF(middleware.CSRFConfig{TrustedProxies: typo}) }},
		{"RateLimit", "middleware: RateLimitConfig.TrustedProxies", func() {
			middleware.RateLimit(middleware.RateLimitConfig{TrustProxyHeaders: true, TrustedProxies: typo})
		}},
		{"RateLimit without proxy headers", "middleware: RateLimitConfig.TrustedProxies", func() { middleware.RateLimit(middleware.RateLimitConfig{TrustedProxies: typo}) }},
		{"RateLimit with its own KeyFunc", "middleware: RateLimitConfig.TrustedProxies", func() {
			middleware.RateLimit(middleware.RateLimitConfig{TrustProxyHeaders: true, KeyFunc: keyByPath, TrustedProxies: typo})
		}},
		{"ratelimit.Config", "ratelimit: Config.TrustedProxies", func() { ratelimit.NewLimiter(ratelimit.Config{TrustForwardedFor: true, TrustedProxies: typo}) }},
		{"ratelimit.Config without forwarded-for", "ratelimit: Config.TrustedProxies", func() { ratelimit.NewLimiter(ratelimit.Config{TrustedProxies: typo}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := fmt.Sprint(mustPanic(t, tc.build))
			wantContains(t, msg, tc.setting)
			wantContains(t, msg, "proxy.internal")
		})
	}
}
