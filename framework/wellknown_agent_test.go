package framework

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/webbotauth"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func startedApp(t *testing.T, a *App) *App {
	t.Helper()
	started, cleanup := startApp(t, a)
	t.Cleanup(cleanup)
	return started
}

func withHost(host string) reqOpt { return func(r *http.Request) { r.Host = host } }

func getOK(t *testing.T, a *App, path string, opts ...reqOpt) *httptest.ResponseRecorder {
	t.Helper()
	rec := serveReq(t, a.router, http.MethodGet, path, nil, opts...)
	wantStatus(t, rec, http.StatusOK)
	return rec
}

func getOKJSON(t *testing.T, a *App, path string, opts ...reqOpt) map[string]any {
	t.Helper()
	return decodeJSON[map[string]any](t, getOK(t, a, path, opts...))
}

func varyTokens(h http.Header) map[string]bool {
	have := map[string]bool{}
	for _, v := range h.Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			have[strings.ToLower(strings.TrimSpace(part))] = true
		}
	}
	return have
}

func postsTitleCfg() entity.EntityConfig {
	return entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}}.WithTimestamps(false)
}

func TestWebBotAuth_ServesJWKS(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP", "kid": "bot-1", "use": "sig", "alg": "EdDSA"}}})))
	body := getOK(t, a, "/.well-known/http-message-signatures-directory").Body.String()
	checkContains(t, body, `"keys"`)
	checkContains(t, body, "bot-1")
}

func TestWebBotAuth_NotConfigured404(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/http-message-signatures-directory", "want 404,")
}

func TestUCP_ServesDiscovery(t *testing.T) {
	a := startedApp(t, NewApp(WithUCP(UCPConfig{ProtocolVersion: "0.1", Services: []map[string]any{{"name": "checkout"}}})))
	body := getOK(t, a, "/.well-known/ucp").Body.String()
	for _, want := range []string{`"protocolVersion"`, "0.1", "checkout"} {
		checkContains(t, body, want)
	}
}

func TestACP_ServesDiscovery(t *testing.T) {
	a := startedApp(t, NewApp(WithACP(ACPConfig{ProtocolVersion: "0.1", APIBaseURL: "https://shop.test/api", Transports: []string{"https"}, CapabilitiesServices: []map[string]any{{"name": "catalog"}}})))
	body := getOK(t, a, "/.well-known/acp.json").Body.String()
	for _, want := range []string{`"protocol"`, `"acp"`, "https://shop.test/api", `"services"`, "catalog"} {
		checkContains(t, body, want)
	}
}

// AgentRateLimitKey: a verified agent is its own bucket, an unverified caller is its IP.
func TestAgentRateLimitKeySplitsAgentFromIP(t *testing.T) {
	key := AgentRateLimitKey()
	r := httptest.NewRequest(http.MethodGet, "/api/feed", nil)
	r.RemoteAddr = "198.51.100.7:9"
	r.Header.Set("X-Forwarded-For", "10.0.0.1")
	wantEq(t, key(r), "198.51.100.7")
	wantEq(t, key(r.WithContext(webbotauth.WithAgent(r.Context(), &webbotauth.Agent{URL: "https://crawler.example/.well-known/http-message-signatures-directory"}))), "agent:https://crawler.example/.well-known/http-message-signatures-directory")
	wantEq(t, key(r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"198.51.100.7"})))), "10.0.0.1")
}

// A peer outside AppConfig.TrustedProxies sending X-Forwarded-For is keyed by its own address.
func TestAgentRateLimitKeyIgnoresUntrustedXFF(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware(), WithConfig(AppConfig{TrustedProxies: []string{"10.0.0.0/8"}}))
	var got []string
	app.Router().Get("/k", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = append(got, AgentRateLimitKey()(r)) }))
	for _, peer := range []string{"203.0.113.5:1", "10.1.2.3:1"} {
		serveReq(t, app.Router(), http.MethodGet, "/k", nil, withHeader("X-Forwarded-For", "1.2.3.4"), func(r *http.Request) { r.RemoteAddr = peer })
	}
	wantTruef(t, slices.Equal(got, []string{"203.0.113.5", "1.2.3.4"}), "keys = %q", got)
}

func TestLLMsLinksMountedManifest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		automatic bool
	}{{"manual", false}, {"automatic", true}} {
		t.Run(tc.name, func(t *testing.T) {
			host := uihost.New(app.NewApp("manifest"), uihost.WithAgentReady(uihost.AgentReadyConfig{Title: "Manifest", AgentCard: &uihost.AgentCardConfig{Name: "Manifest", MCPEndpoint: "/mcp"}}))
			opts := []AppOption{WithConfig(AppConfig{Name: "manifest"}), WithSecret("manifest-test-secret-with-32-bytes")}
			if tc.automatic {
				opts = append(opts, WithMCP())
			}
			a := NewUIHostApp(host, opts...)
			if !tc.automatic {
				a.Router().Get("/mcp", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
			}
			started := startedApp(t, a)
			body := serveReq(t, started.router, http.MethodGet, "/llms.txt", nil).Body.String()
			wantContains(t, body, "[MCP endpoint](/mcp)")
			linked := strings.Contains(body, "[MCP manifest]")
			mounted := serveReq(t, started.router, http.MethodGet, "/.well-known/mcp.json", nil).Code == http.StatusOK
			checkFalsef(t, linked != mounted || mounted != tc.automatic, "manifest linked=%t mounted=%t automatic=%t", linked, mounted, tc.automatic)
		})
	}
}

type isAgenticScreen struct{}

func (isAgenticScreen) Load(context.Context) error { return nil }
func (isAgenticScreen) Render() render.HTML {
	return render.HTML("<html><head><title>Home</title></head><body><h1>Home</h1><h2>What it does</h2><p>Generates barcodes.</p></body></html>")
}
func (s isAgenticScreen) RenderCtx(context.Context) render.HTML { return s.Render() }

type scorecardCheck struct {
	name string
	pass bool
}

func reportScorecard(t *testing.T, label string, checks []scorecardCheck) int {
	t.Helper()
	passed := 0
	for _, c := range checks {
		if c.pass {
			passed++
		} else {
			t.Errorf("FAIL: %s", c.name)
		}
	}
	t.Logf("%s: %d/%d passed", label, passed, len(checks))
	return passed
}

func isOpenAPISelfDescribing(r *httptest.ResponseRecorder) bool {
	if r.Code != http.StatusOK || !strings.Contains(r.Header().Get("Content-Type"), "json") {
		return false
	}
	var spec struct {
		Paths map[string]map[string]struct {
			OperationID string         `json:"operationId"`
			Description string         `json:"description"`
			Summary     string         `json:"summary"`
			Responses   map[string]any `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &spec); err != nil || len(spec.Paths) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, ops := range spec.Paths {
		for _, op := range ops {
			if op.OperationID == "" || seen[op.OperationID] || (op.Description == "" && op.Summary == "") || len(op.Responses) == 0 {
				return false
			}
			seen[op.OperationID] = true
		}
	}
	return true
}

func recMatch(r *httptest.ResponseRecorder, code int, ctSub string, bodySubs ...string) bool {
	if r.Code != code || !strings.Contains(r.Header().Get("Content-Type"), ctSub) {
		return false
	}
	body := r.Body.String()
	for _, sub := range bodySubs {
		if !strings.Contains(body, sub) {
			return false
		}
	}
	return true
}

func hostGetter(t *testing.T, a *App, host string) func(path, accept string) *httptest.ResponseRecorder {
	return func(path, accept string) *httptest.ResponseRecorder {
		opts := []reqOpt{withHost(host)}
		if accept != "" {
			opts = append(opts, withHeader("Accept", accept))
		}
		return serveReq(t, a.router, http.MethodGet, path, nil, opts...)
	}
}

// TestAgentReady_IsAgentic replicates the framework-reproducible checks of the is-agentic.com scanner.
func TestAgentReady_IsAgentic(t *testing.T) {
	botsOn, mdNeg := true, true
	coreApp := app.NewApp("isagentic")
	coreApp.RegisterScreen(app.NewScreen("/", &isAgenticScreen{}).WithTitle("Home"), nil)
	host := uihost.New(coreApp,
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://isagentic.test"}),
		uihost.WithRobots(uihost.RobotsConfig{}),
		uihost.WithPublicLLMMD(),
		uihost.WithOrganization(uihost.OrganizationConfig{
			Name: "IsAgentic Test Co", URL: "https://isagentic.test", Email: "hello@isagentic.test", ContactType: "customer support",
			Address: uihost.PostalAddress{Street: "1 Test Way", Locality: "Testville", Region: "TS", PostalCode: "00001", Country: "US"},
		}),
		uihost.WithAgentReady(uihost.AgentReadyConfig{
			Title: "IsAgentic", Summary: "Scorecard test app for the is-agentic checks.",
			AllowAIBots: &botsOn, ContentNegotiation: &mdNeg, OpenAPIEndpoint: "/openapi.json",
			WhenToUse: "Reach for this service when you need barcodes generated or decoded programmatically.",
			CLI:       &uihost.CLIToolConfig{Name: "isagentic", Install: "npm install -g @isagentic/cli", Docs: "/docs/cli"},
			AgentCard: &uihost.AgentCardConfig{Name: "IsAgentic", MCPEndpoint: "/mcp"},
		}),
	)
	fwApp := NewUIHostApp(host, WithConfig(AppConfig{Name: "isagentic"}), WithMCP(), WithPublicOpenAPI(), WithDB(bannerTestDB(t)))
	fwApp.Entity("posts", postsTitleCfg())
	get := hostGetter(t, startedApp(t, fwApp), "isagentic.test")
	json404, md404 := get("/definitely-not-here", "application/json"), get("/definitely-not-here", "text/markdown")
	hostile404 := get("/<script>alert(1)</script>", "text/markdown")
	mdHome, htmlHome := get("/", "text/markdown"), get("/", "")
	llms := get("/llms.txt", "").Body.String()
	reportScorecard(t, "is-agentic scorecard", []scorecardCheck{
		{"openapi-spec-self-describing", isOpenAPISelfDescribing(get("/openapi.json", "application/json"))},
		{"json-404-problem", recMatch(json404, http.StatusNotFound, "json", "404")},
		{"markdown-404-recovery", recMatch(md404, http.StatusNotFound, "text/markdown", "](/")},
		{"markdown-404-no-reflection", hostile404.Code == http.StatusNotFound && !strings.Contains(hostile404.Body.String(), "<script>")},
		{"vary-accept-on-negotiated-page", varyTokens(mdHome.Header())["accept"] && varyTokens(htmlHome.Header())["accept"]},
		{"vary-accept-on-negotiated-404", varyTokens(md404.Header())["accept"] && varyTokens(json404.Header())["accept"]},
		{"llms-when-to-use", strings.Contains(llms, "## When to use") && strings.Contains(llms, "Reach for this service")},
		{"llms-cli-section", strings.Contains(llms, "npm install -g @isagentic/cli")},
		{"llms-links-api-and-mcp", strings.Contains(llms, "/openapi.json") && strings.Contains(llms, "/mcp")},
		{"mcp-manifest", recMatch(get("/.well-known/mcp.json", ""), http.StatusOK, "json", "/mcp", "streamable")},
		{"api-json-error", recMatch(get("/api/definitely/not/routed", "application/json"), http.StatusNotFound, "application/problem+json", `"status":404`)},
		{"api-record-miss-json", recMatch(get("/api/posts/does-not-exist", "application/json"), http.StatusNotFound, "json")},
		{"q0-exclusion-falls-back-to-html", recMatch(get("/definitely-not-here", "application/problem+json;q=0, text/markdown;q=0, text/html"), http.StatusNotFound, "text/html")},
		{"org-jsonld", recMatch(htmlHome, http.StatusOK, "", "application/ld+json", `"Organization"`, `"contactPoint"`, `"PostalAddress"`)},
	})
}

func TestAgentReady_Scorecard_AllElevenPass(t *testing.T) {
	botsOn, mdNeg := true, true
	coreApp := app.NewApp("scorecard")
	coreApp.RegisterScreen(app.NewScreen("/", &isAgenticScreen{}).WithTitle("Home"), nil)
	host := uihost.New(coreApp,
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://scorecard.test"}),
		uihost.WithRobots(uihost.RobotsConfig{}),
		uihost.WithPublicLLMMD(),
		uihost.WithAgentReady(uihost.AgentReadyConfig{
			Title: "Scorecard", Summary: "Scorecard test app.", AllowAIBots: &botsOn,
			ContentSignals: "ai-train=no, search=yes, ai-input=yes", ContentNegotiation: &mdNeg,
			AgentCard: &uihost.AgentCardConfig{Name: "Scorecard", MCPEndpoint: "/mcp"},
		}),
	)
	fwApp := NewUIHostApp(host, WithConfig(AppConfig{Name: "scorecard"}), WithMCP(),
		WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://scorecard.test"}),
		WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://scorecard.test"}),
	)
	fwApp.Entity("posts", postsTitleCfg())
	get := hostGetter(t, startedApp(t, fwApp), "scorecard.test")
	robots := get("/robots.txt", "")
	robotsBody := robots.Body.String()
	passed := reportScorecard(t, "agent-ready scorecard", []scorecardCheck{
		{"robots-txt", recMatch(robots, http.StatusOK, "text/plain", "User-agent:")},
		{"sitemap", recMatch(get("/sitemap.xml", ""), http.StatusOK, "xml")},
		{"link-headers", get("/", "").Header().Get("Link") != ""},
		{"markdown-negotiation", recMatch(get("/", "text/markdown"), http.StatusOK, "text/markdown")},
		{"ai-bot-rules", regexp.MustCompile(`(?i)gptbot|claude-web|anthropic-ai|google-extended|perplexitybot|ccbot|bytespider`).MatchString(robotsBody)},
		{"content-signals", regexp.MustCompile(`(?im)^content-signal:`).MatchString(robotsBody)},
		{"api-catalog", get("/.well-known/api-catalog", "").Code == http.StatusOK},
		{"oauth-protected-resource", get("/.well-known/oauth-protected-resource", "").Code == http.StatusOK},
		{"mcp-server-card", get("/.well-known/mcp/server-card.json", "").Code == http.StatusOK},
		{"agent-skills-index", get("/.well-known/agent-skills/index.json", "").Code == http.StatusOK},
		{"oauth-authorization-server", get("/.well-known/oauth-authorization-server", "").Code == http.StatusOK},
	})
	checkEq(t, passed, 11)
}

func TestAuthMD_ServesMarkdown(t *testing.T) {
	a := startedApp(t, NewApp(WithAuthMD(AuthMDConfig{Markdown: "# Agent auth\n\nRegister at /agent/register."})))
	rec := getOK(t, a, "/auth.md")
	checkContains(t, rec.Header().Get("Content-Type"), "text/markdown")
	checkContains(t, rec.Body.String(), "# Agent auth")
}

func TestAuthMD_NotConfigured404(t *testing.T) {
	expectDefaultApp404(t, "/auth.md", "want 404 without WithAuthMD,")
}

func TestAuthMD_AgentAuthMergedIntoAS(t *testing.T) {
	a := startedApp(t, NewApp(
		WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://ex.test"}),
		WithAuthMD(AuthMDConfig{Markdown: "# auth", AgentAuth: &AgentAuthBlock{IdentityEndpoint: "https://ex.test/agent/identity", ClaimEndpoint: "https://ex.test/agent/identity/claim"}}),
	))
	body := getOK(t, a, "/.well-known/oauth-authorization-server", withHost("ex.test")).Body.String()
	for _, want := range []string{`"agent_auth"`, `"identity_endpoint"`, "https://ex.test/agent/identity", `"identity_types_supported"`, "anonymous", `"skill"`} {
		checkContains(t, body, want)
	}
}

// TestContractToolsRegisterWithIntrospection guards the wiring.
func TestContractToolsRegisterWithIntrospection(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "contracts-mcp"}), WithMCP(), WithMCPIntrospection())
	mustInit(t, app)
	wantErr(t, app.registerContractTools(), "contract tools were not registered during init")
}

func TestContractsExplainToolReturnsTheWholeRule(t *testing.T) {
	out, err := NewApp(WithConfig(AppConfig{Name: "contracts-explain"})).toolContractsExplain(t.Context(), map[string]any{"rule": "routing/colon-path-parameter"})
	must(t, err)
	view, ok := out.(contractRuleView)
	wantTruef(t, ok, "unexpected type %T", out)
	checkEq(t, view.ID, contracts.RuleColonPathParam)
	for name, val := range map[string]string{"Why": view.Why, "Fix": view.Fix, "DocCommand": view.DocCommand, "Suppress": view.Suppress} {
		checkFalsef(t, val == "", "%s is empty", name)
	}
	checkTrue(t, len(view.Examples) > 0, "no example pair returned")
}

func TestContractsExplainToolRejectsUnknownRule(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "contracts-explain-bad"}))
	wantErr(t, err2(app.toolContractsExplain(t.Context(), map[string]any{"rule": "GOFASTR9999"})), "unknown rule accepted")
	_, err := app.toolContractsExplain(t.Context(), map[string]any{"rule": "colon-path"})
	wantErrContains(t, err, "did you mean")
	checkErrContains(t, err, contracts.RuleColonPathParam)
}

func TestContractsListFiltersByCapability(t *testing.T) {
	out, err := NewApp(WithConfig(AppConfig{Name: "contracts-list"})).toolContractsList(t.Context(), map[string]any{"capability": "routing"})
	must(t, err)
	rules := out.(map[string]any)["rules"].([]contractRuleView)
	wantTrue(t, len(rules) > 0, "no routing rules returned")
	for _, r := range rules {
		checkEq(t, r.Capability, string(contracts.CapRouting), r.ID)
		checkEq(t, r.Why, "", r.ID)
	}
}

func TestContractsCapabilitiesToolSummarises(t *testing.T) {
	out, err := NewApp(WithConfig(AppConfig{Name: "contracts-caps"})).toolContractsCapabilities(t.Context(), nil)
	must(t, err)
	doc := unmarshalJSON[struct {
		Verify       string `json:"verify"`
		Capabilities []struct {
			Name                           string `json:"name"`
			Rules, Errors, Warnings, Infos int
		} `json:"capabilities"`
	}](t, mustMarshalJSON(t, out))
	checkFalse(t, doc.Verify == "", "missing verify command")
	wantTrue(t, len(doc.Capabilities) > 0, "no capabilities returned")
	total, prev := 0, -1
	for _, c := range doc.Capabilities {
		checkTruef(t, c.Rules > 0, "%s has 0 rules", c.Name)
		checkEq(t, c.Errors+c.Warnings+c.Infos, c.Rules, c.Name)
		order := contracts.Capability(c.Name).Order()
		checkTruef(t, order > prev, "%s out of report order", c.Name)
		prev = order
		total += c.Rules
	}
	checkEq(t, total, len(contracts.AllRules()))
}

func TestContractsListWithoutFilterReturnsEverything(t *testing.T) {
	out, err := NewApp(WithConfig(AppConfig{Name: "contracts-list-all"})).toolContractsList(t.Context(), map[string]any{})
	must(t, err)
	m := out.(map[string]any)
	checkAnyEq(t, m["count"], len(contracts.AllRules()))
	note, _ := m["note"].(string)
	checkFalse(t, note == "", "missing default posture note")
}

func TestContractsListRejectsAnUnknownCapability(t *testing.T) {
	wantErr(t, err2(NewApp(WithConfig(AppConfig{Name: "contracts-list-bad"})).toolContractsList(t.Context(), map[string]any{"capability": "nonsense"})), "unknown capability accepted")
}

func TestContractsExplainRequiresARule(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "contracts-explain-empty"}))
	wantErr(t, err2(app.toolContractsExplain(t.Context(), map[string]any{})), "missing rule accepted")
	wantErr(t, err2(app.toolContractsExplain(t.Context(), map[string]any{"rule": "   "})), "blank rule accepted")
}

func TestEntityMCPToolsCRUDLifecycle(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		app := NewApp(WithDB(db))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "body", Type: schema.Text}, {Name: "status", Type: schema.String}}, Exposure: &entity.ExposureConfig{MCP: true}})
		created := callMCPTool(t, app.MCP, "posts_create", map[string]any{"title": "Hello MCP", "body": "Created through a tool", "status": "draft"}).(map[string]any)
		id, _ := created["id"].(string)
		wantFalse(t, id == "", "create missing id")
		wantAnyEq(t, callMCPTool(t, app.MCP, "posts_get", map[string]any{"id": id}).(map[string]any)["title"], "Hello MCP")
		wantAnyEq(t, callMCPTool(t, app.MCP, "posts_update", map[string]any{"id": id, "title": "Hello MCP", "status": "published"}).(map[string]any)["status"], "published")
		wantEq(t, len(callMCPTool(t, app.MCP, "posts_list", map[string]any{"limit": 10}).(map[string]any)["data"].([]any)), 1)
		wantAnyEq(t, callMCPTool(t, app.MCP, "posts_delete", map[string]any{"id": id}).(map[string]any)["deleted"], true)
	})
}

func TestCustomEndpointHTTPAndMCPRegistration(t *testing.T) {
	app := NewApp()
	app.Entity("posts", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}, Exposure: &entity.ExposureConfig{CRUD: new(false)}, Endpoints: []entity.Endpoint{{
		Method: http.MethodPost, Path: "{id}/publish", Name: "posts_publish", Description: "Publish a post", MCP: true,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.PathValue("id") + ":published")) }),
		MCPHandler: func(_ context.Context, p map[string]any) (any, error) {
			return map[string]any{"id": p["id"], "status": "published"}, nil
		},
	}}})
	harnessAs(t, app, "u1").Request(http.MethodPost, "/posts/post-1/publish", nil).Execute().AssertStatus(t, http.StatusOK).AssertBodyContains(t, "post-1:published")
	wantAnyEq(t, callMCPTool(t, app.MCP, "posts_publish", map[string]any{"id": "post-1"}).(map[string]any)["status"], "published")
}

// callMCPTool dispatches a tool call with an authenticated caller in context.
func callMCPTool(t *testing.T, server *mcp.Server, name string, params map[string]any) any {
	t.Helper()
	ctx := handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"})
	resp := server.HandleRequest(ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: mustMarshalJSON(t, map[string]any{"name": name, "arguments": params})})
	wantTruef(t, resp.Error == nil, "MCP tool %s failed: %v", name, resp.Error)
	result := unmarshalJSON[struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}](t, mustMarshalJSON(t, resp.Result))
	return unmarshalJSON[any](t, []byte(result.Content[0].Text))
}

func openMemDB(t *testing.T) *sql.DB { t.Helper(); return sqltest.OpenMemory(t) }

// GroupEntity sets BasePath so grouped MCP tools dispatch to the mounted group path.
func TestGroupEntityMCPToolsReachGroupedRoutes(t *testing.T) {
	db := openMemDB(t)
	app := NewApp(WithDB(db))
	app.GroupEntity(app.Group("/api"), "widgets", entity.EntityConfig{Exposure: &entity.ExposureConfig{MCP: true, Public: true}, Fields: []schema.Field{{Name: "name", Type: schema.String}}})
	mustAutoMigrate(t, db, app)
	mustf(t, err2(app.MCP.CallTool(context.Background(), "widgets_list", map[string]any{})), "widgets_list")
}

// Nested groups must dispatch using the full composed prefix.
func TestNestedGroupEntityMCPToolsReachRoutes(t *testing.T) {
	db := openMemDB(t)
	app := NewApp(WithDB(db))
	app.GroupEntity(app.Group("/api").Group("/v2"), "gadgets", entity.EntityConfig{Exposure: &entity.ExposureConfig{MCP: true, Public: true}, Fields: []schema.Field{{Name: "name", Type: schema.String}}})
	mustAutoMigrate(t, db, app)
	mustf(t, err2(app.MCP.CallTool(context.Background(), "gadgets_list", map[string]any{})), "gadgets_list")
}

func TestGroupClaimsQueuedEndpoints(t *testing.T) {
	app := NewApp()
	queued := entity.Endpoint{Method: "POST", Path: "{id}/revoke", Public: true, Handler: http.HandlerFunc(noContent)}
	app.EntityEndpoints("licenses", queued)
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}, Endpoints: []entity.Endpoint{{Method: "POST", Path: "{id}/renew", Public: true, Handler: http.HandlerFunc(noContent)}}}
	app.GroupEntity(app.Group("/v1"), "licenses", cfg)
	for _, action := range []string{"revoke", "renew"} {
		checkStatus(t, serveReq(t, app.Router(), "POST", "/v1/licenses/abc/"+action, nil), http.StatusNoContent)
	}
	must(t, app.checkQueuedEndpointsClaimed())
	wantEq(t, len(cfg.Endpoints), 1)
}

func TestGroupRefusalKeepsEndpointQueue(t *testing.T) {
	app := NewApp()
	g := app.Group("/v1")
	ep := entity.Endpoint{Method: "POST", Path: "{id}/revoke", Public: true, Handler: http.HandlerFunc(noContent)}
	app.EntityEndpoints("licenses", ep)
	mustPanic(t, func() { app.GroupEntity(g, "licenses", entity.EntityConfig{Endpoints: []entity.Endpoint{ep}}) })
	wantFalse(t, len(app.pendingEndpoints["licenses"]) != 1 || len(app.Registry.All()) != 0 || app.checkQueuedEndpointsClaimed() == nil, "failed registration corrupted queue")
	app.GroupEntity(g, "licenses", entity.EntityConfig{})
	mustf(t, app.checkQueuedEndpointsClaimed(), "retry did not claim queued endpoints")
}

// One entity registered into two version groups gets the queued endpoints in both.
func TestEveryGroupGetsQueuedEndpoints(t *testing.T) {
	app := NewApp()
	app.EntityEndpoints("licenses", entity.Endpoint{Method: "POST", Path: "{id}/revoke", Public: true, Handler: http.HandlerFunc(noContent)})
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}}
	for _, p := range []string{"/v1", "/v2"} {
		app.GroupEntity(app.Group(p), "licenses", cfg)
		checkStatus(t, serveReq(t, app.Router(), "POST", p+"/licenses/abc/revoke", nil), http.StatusNoContent)
	}
	mustf(t, app.checkQueuedEndpointsClaimed(), "claimed queue reported unregistered")
}

func TestOAuthMetadataRefusesInvalidURLs(t *testing.T) {
	for _, res := range []string{"", "not-a-url", "/api", "http://api.example", "https:///api", "https://api.example/#fragment", "https://api.example/#", "https://user@api.example"} {
		t.Run("resource/"+res, func(t *testing.T) {
			err := NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: res})).Start("not-an-address")
			wantErrContains(t, err, "OAuth protected resource")
			wantErrContains(t, err, "Resource")
		})
	}
	for _, iss := range []string{"", "issuer", "http://auth.example", "https:///issuer", "https://auth.example/#fragment", "https://auth.example/?query", "https://auth.example/?", "https://user@auth.example"} {
		t.Run("issuer/"+iss, func(t *testing.T) {
			err := NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example/v1?audience=app", AuthorizationServers: []string{iss}})).Start("not-an-address")
			wantErrContains(t, err, "AuthorizationServers[0]")
		})
	}
}

func TestOAuthMetadataAllowsResourceQuery(t *testing.T) {
	err := NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example/v1?audience=app", AuthorizationServers: []string{"https://auth.example/issuer"}})).Start("not-an-address")
	wantErr(t, err, "expected address validation error")
	wantNotContains(t, err.Error(), "OAuth protected resource")
}

// TestOAuthProtectedResource_OptionalFields pins every optional RFC 9728 metadata field.
func TestOAuthProtectedResource_OptionalFields(t *testing.T) {
	cfg := OAuthProtectedResourceConfig{
		Resource: "https://api.example.test", AuthorizationServers: []string{"https://auth.example.test"},
		ScopesSupported: []string{"read", "write"}, BearerMethodsSupported: []string{"header", "body"},
		JWKSURI: "https://api.example.test/.well-known/jwks.json", ResourceName: "Example API",
		ResourceDocumentation: "https://api.example.test/docs", ResourcePolicyURI: "https://api.example.test/privacy",
		ResourceTOSURI: "https://api.example.test/tos",
	}
	doc := getOKJSON(t, startedApp(t, NewApp(WithOAuthProtectedResource(cfg))), "/.well-known/oauth-protected-resource")
	for k, want := range map[string]string{
		"resource": cfg.Resource, "jwks_uri": cfg.JWKSURI, "resource_name": cfg.ResourceName,
		"resource_documentation": cfg.ResourceDocumentation, "resource_policy_uri": cfg.ResourcePolicyURI, "resource_tos_uri": cfg.ResourceTOSURI,
	} {
		checkAnyEq(t, doc[k], want)
	}
	for k, want := range map[string][]string{
		"authorization_servers": cfg.AuthorizationServers, "scopes_supported": cfg.ScopesSupported, "bearer_methods_supported": cfg.BearerMethodsSupported,
	} {
		got, _ := doc[k].([]any)
		var strs []string
		for _, v := range got {
			s, _ := v.(string)
			strs = append(strs, s)
		}
		checkTruef(t, slices.Equal(strs, want), "%s = %v, want %v", k, strs, want)
	}
}

// TestOAuthProtectedResource_BearerDefaultsToHeader pins the RFC 6750 default and omitted optional fields.
func TestOAuthProtectedResource_BearerDefaultsToHeader(t *testing.T) {
	doc := getOKJSON(t, startedApp(t, NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example.test"}))), "/.well-known/oauth-protected-resource")
	got, _ := doc["bearer_methods_supported"].([]any)
	checkFalsef(t, len(got) != 1 || got[0] != "header", "bearer_methods_supported = %v", got)
	for _, key := range []string{"jwks_uri", "resource_name", "resource_documentation", "resource_policy_uri", "resource_tos_uri", "authorization_servers", "scopes_supported"} {
		checkNoMapKey(t, doc, key)
	}
}

// TestOAuthProtectedResourceServesThePathInsertedURL verifies RFC 9728 §3.1 path-inserted URLs.
func TestOAuthProtectedResourceServesThePathInsertedURL(t *testing.T) {
	a := startedApp(t, NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example.com/mcp", AuthorizationServers: []string{"https://auth.example.com"}})))
	for _, p := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		wantAnyEq(t, getOKJSON(t, a, p)["resource"], "https://api.example.com/mcp")
	}
}

// TestOAuthResourceMetadataPathsRefuseNonLiteralPaths: only literal router paths get a dedicated route.
func TestOAuthResourceMetadataPathsRefuseNonLiteralPaths(t *testing.T) {
	for res, want := range map[string]int{
		"https://api.example.com": 1, "https://api.example.com/": 1, "https://api.example.com/mcp/": 2,
		"https://api.example.com/v1/mcp": 2, "https://api.example.com/{id}": 1, "https://api.example.com/a/../b": 1,
		"https://api.example.com/a%2Fb": 1, "https://api.example.com/a b": 1, "https://api.example.com//double": 1,
	} {
		checkEq(t, len((&OAuthProtectedResourceConfig{Resource: res}).metadataPaths()), want, res)
	}
}

func TestOAuthProtectedResource_Handler(t *testing.T) {
	app := NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example", AuthorizationServers: []string{"https://auth.example"}, ScopesSupported: []string{"read", "write"}, ResourceName: "Example API"}))
	rec := httptest.NewRecorder()
	app.handleOAuthProtectedResource(rec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil))
	wantStatus(t, rec, http.StatusOK)
	checkContains(t, rec.Header().Get("Content-Type"), "application/json")
	doc := decodeJSON[map[string]any](t, rec)
	checkAnyEq(t, doc["resource"], "https://api.example")
	checkAnyEq(t, doc["resource_name"], "Example API")
	m, _ := doc["bearer_methods_supported"].([]any)
	checkFalsef(t, len(m) != 1 || m[0] != "header", "bearer_methods_supported = %v", m)
	as, _ := doc["authorization_servers"].([]any)
	checkFalsef(t, len(as) != 1 || as[0] != "https://auth.example", "authorization_servers = %v", as)
}

func TestOAuthProtectedResource_NotConfigured404(t *testing.T) {
	rec := httptest.NewRecorder()
	NewApp().handleOAuthProtectedResource(rec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil))
	checkStatus(t, rec, http.StatusNotFound)
}

func TestOAuthProtectedResource_RouteMounted(t *testing.T) {
	doc := getOKJSON(t, startedApp(t, NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example"}))), "/.well-known/oauth-protected-resource")
	checkAnyEq(t, doc["resource"], "https://api.example")
}

func TestOAuthProtectedResource_NotMountedByDefault(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/oauth-protected-resource", "without the option, route should be absent (404);")
}

const pinnedJWKSBody = "{\n  \"keys\": [\n    {\n      \"kid\": \"bot-1\",\n      \"kty\": \"OKP\",\n      \"use\": \"sig\"\n    }\n  ]\n}"

// TestWebBotAuth_PublishingBytesPinnedWhenVerifyUnset pins the exact JWKS directory bytes.
func TestWebBotAuth_PublishingBytesPinnedWhenVerifyUnset(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP", "kid": "bot-1", "use": "sig"}}})))
	rec := getOK(t, a, "/.well-known/http-message-signatures-directory")
	checkEq(t, strings.TrimRight(rec.Body.String(), "\n"), pinnedJWKSBody)
	checkEq(t, rec.Header().Get("Content-Type"), "application/json; charset=utf-8")
}

// TestWebBotAuth_PublishingBytesIdenticalWithVerifySet: enabling verification keeps the document identical.
func TestWebBotAuth_PublishingBytesIdenticalWithVerifySet(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP", "kid": "bot-1", "use": "sig"}}, Verify: &WebBotAuthVerifyConfig{}})))
	checkEq(t, strings.TrimRight(getOK(t, a, "/.well-known/http-message-signatures-directory").Body.String(), "\n"), pinnedJWKSBody)
}

// TestWebBotAuth_VerifyNilAddsNothing: without Verify, requests pass through untouched.
func TestWebBotAuth_VerifyNilAddsNothing(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP"}}})))
	a.router.Get("/probe", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkTrue(t, VerifiedAgent(r.Context()) == nil, "VerifiedAgent non-nil without Verify")
		w.WriteHeader(http.StatusOK)
	}))
	wantStatus(t, serveReq(t, a.router, http.MethodGet, "/probe", nil, withHeader("Signature-Input", `sig1=("@authority");tag="web-bot-auth"`)), http.StatusOK)
}

// TestWebBotAuth_ObserveModePassesThrough: observe mode serves unsigned traffic.
func TestWebBotAuth_ObserveModePassesThrough(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP"}}, Verify: &WebBotAuthVerifyConfig{}})))
	a.router.Get("/probe", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkTrue(t, VerifiedAgent(r.Context()) == nil, "unsigned request annotated as verified")
		w.WriteHeader(http.StatusOK)
	}))
	wantStatus(t, serveReq(t, a.router, http.MethodGet, "/probe", nil), http.StatusOK)
}

// TestWebBotAuth_RequireModeBlocksUnsigned: require mode 403s unsigned traffic with Accept-Signature.
func TestWebBotAuth_RequireModeBlocksUnsigned(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP"}}, Verify: &WebBotAuthVerifyConfig{Require: true}})))
	a.router.Get("/probe", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("require mode served unsigned traffic") }))
	rec := serveReq(t, a.router, http.MethodGet, "/probe", nil)
	wantStatus(t, rec, http.StatusForbidden)
	checkFalse(t, rec.Header().Get("Accept-Signature") == "", "403 carries no Accept-Signature")
}

func TestVerifiedAgent_PlainContext(t *testing.T) {
	checkTrue(t, VerifiedAgent(context.Background()) == nil, "plain context VerifiedAgent must be nil")
}

// WebBotAuthVerifyConfig.MaxValidity reaches the verifier, and zero keeps the default.
func TestWebBotAuth_MaxValidityWired(t *testing.T) {
	for _, tc := range []struct{ cfg, want time.Duration }{{0, webbotauth.DefaultMaxValidity}, {time.Minute, time.Minute}} {
		a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Verify: &WebBotAuthVerifyConfig{MaxValidity: tc.cfg}})))
		checkEq(t, a.webBotAuthVerifier.MaxValidity(), tc.want)
	}
}

// Well-known base URLs come from AppConfig.BaseURL when set, and X-Forwarded-Proto only from TrustedProxies.
func TestWellKnownBaseNotSpoofable(t *testing.T) {
	cardURL := func(t *testing.T, cfg AppConfig, host, proto, remote string) string {
		t.Helper()
		fw := NewApp(WithMCP(), WithConfig(cfg))
		fw.Entity("posts", postsTitleCfg())
		opts := []reqOpt{withHost(host), func(r *http.Request) { r.RemoteAddr = remote }}
		if proto != "" {
			opts = append(opts, withHeader("X-Forwarded-Proto", proto))
		}
		card := decodeJSON[struct {
			Remotes []struct {
				URL string `json:"url"`
			} `json:"remotes"`
		}](t, getOK(t, startedApp(t, fw), "/.well-known/mcp/server-card.json", opts...))
		wantTrue(t, len(card.Remotes) > 0, "card has no remotes")
		return card.Remotes[0].URL
	}
	t.Run("configured base wins over Host and proto", func(t *testing.T) {
		got := cardURL(t, AppConfig{BaseURL: "https://app.example.com"}, "evil.example", "http", "203.0.113.9:4444")
		checkTruef(t, strings.HasPrefix(got, "https://app.example.com/"), "spoofed Host/proto: %q", got)
	})
	t.Run("forwarded proto ignored from an untrusted peer", func(t *testing.T) {
		got := cardURL(t, AppConfig{TrustedProxies: []string{"10.0.0.0/8"}}, "app.example.com", "https", "203.0.113.9:4444")
		checkFalsef(t, strings.HasPrefix(got, "https://"), "untrusted X-Forwarded-Proto: %q", got)
	})
	t.Run("forwarded proto honored from a trusted proxy", func(t *testing.T) {
		got := cardURL(t, AppConfig{TrustedProxies: []string{"10.0.0.0/8"}}, "app.example.com", "https", "10.1.2.3:4444")
		checkTruef(t, strings.HasPrefix(got, "https://"), "trusted X-Forwarded-Proto ignored: %q", got)
	})
}

// TestMCPServerCard_NameDerivedFromConfig pins reverse-DNS card naming and catalog displayName.
func TestMCPServerCard_NameDerivedFromConfig(t *testing.T) {
	const appName = "My Cool App_v2.io"
	a := startedApp(t, NewApp(WithConfig(AppConfig{Name: appName}), WithMCP()))
	checkAnyEq(t, getOKJSON(t, a, "/mcp/server-card")["name"], "io.gofastr/my-cool-app-v2-io")
	entries, _ := getOKJSON(t, a, "/.well-known/mcp/catalog.json")["entries"].([]any)
	wantTrue(t, len(entries) > 0, "catalog has no entries")
	first := entries[0].(map[string]any)
	checkAnyEq(t, first["displayName"], appName)
	checkAnyEq(t, first["identifier"], "urn:air:io.gofastr/my-cool-app-v2-io")
}

// TestMCPServerCard_NameFallsBackForAllInvalidChars pins fallback to "app" when all chars are stripped.
func TestMCPServerCard_NameFallsBackForAllInvalidChars(t *testing.T) {
	a := startedApp(t, NewApp(WithConfig(AppConfig{Name: "🎉✨"}), WithMCP()))
	checkAnyEq(t, getOKJSON(t, a, "/mcp/server-card")["name"], "io.gofastr/app")
}

// TestWellKnownCardVariesOnInputs: the MCP server card declares Vary on Host and X-Forwarded-Proto.
func TestWellKnownCardVariesOnInputs(t *testing.T) {
	a := startedApp(t, NewApp(WithMCP()))
	for _, path := range []string{"/.well-known/mcp/server-card.json", "/mcp/server-card"} {
		rec := getOK(t, a, path, withHost("cards.example"), withHeader("X-Forwarded-Proto", "https"))
		have := varyTokens(rec.Header())
		for _, want := range []string{"host", "x-forwarded-proto"} {
			checkTruef(t, have[want], "SECURITY: [wellknown] %s Vary missing %q (%q)", path, want, rec.Header().Values("Vary"))
		}
	}
}

// TestAgentSkillsIndexNoConfigMutation pins that serving /.well-known/agent-skills/index.json never mutates App config.
func TestAgentSkillsIndexNoConfigMutation(t *testing.T) {
	a := startedApp(t, NewApp(WithAgentSkills([]AgentSkillEntry{{Name: "a", URL: "https://ex.test/a.md"}, {Name: "b", URL: "https://ex.test/b.md"}, {Name: "c", URL: "https://ex.test/c.md"}})))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			checkStatus(t, serveReq(t, a.router, http.MethodGet, "/.well-known/agent-skills/index.json", nil), http.StatusOK)
		})
	}
	wg.Wait()
	doc := decodeJSON[struct {
		Skills []AgentSkillEntry `json:"skills"`
	}](t, getOK(t, a, "/.well-known/agent-skills/index.json"))
	wantFalsef(t, len(doc.Skills) != 3 || doc.Skills[0].Type != "skill-md", "response skills = %+v", doc.Skills)
	wantEq(t, a.agentSkills[0].Type, "", "SECURITY: [agent-skills-mutation]")
}

// Property: every well-known discovery endpoint sets X-Content-Type-Options: nosniff even without DefaultMiddleware.
func TestWellKnownSetsNoSniff(t *testing.T) {
	fw := NewApp(
		WithoutDefaultMiddleware(), WithMCP(),
		WithAgentSkills([]AgentSkillEntry{{Name: "a", URL: "https://ex.test/a.md"}}),
		WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://auth.example"}),
		WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://ex.test/api"}),
		WithOpenAIAppsChallenge("tok-123"), WithAuthMD(AuthMDConfig{Markdown: "# Auth"}),
		WithWebBotAuth(WebBotAuthConfig{}), WithUCP(UCPConfig{}), WithACP(ACPConfig{}),
	)
	fw.Entity("posts", postsTitleCfg())
	a := startedApp(t, fw)
	for _, p := range []string{
		"/auth.md", "/.well-known/http-message-signatures-directory", "/.well-known/ucp", "/.well-known/acp.json",
		"/.well-known/api-catalog", "/.well-known/mcp/server-card.json", "/mcp/server-card", "/.well-known/mcp/catalog.json",
		"/.well-known/mcp.json", "/.well-known/agent-skills/index.json", "/.well-known/oauth-authorization-server",
		"/.well-known/openai-apps-challenge", "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/api",
	} {
		checkEq(t, getOK(t, a, p).Header().Get("X-Content-Type-Options"), "nosniff", p)
	}
}

func expectDefaultApp404(t *testing.T, route, wantPrefix string) {
	t.Helper()
	rec := serveReq(t, startedApp(t, NewApp()).router, http.MethodGet, route, nil)
	checkTruef(t, rec.Code == http.StatusNotFound, "%s got %d", wantPrefix, rec.Code)
}

func fetchCatalogLinkset(t *testing.T, a *App) []map[string]any {
	t.Helper()
	rec := getOK(t, startedApp(t, a), "/.well-known/api-catalog")
	checkContains(t, rec.Header().Get("Content-Type"), "application/linkset+json")
	return decodeJSON[struct {
		Linkset []map[string]any `json:"linkset"`
	}](t, rec).Linkset
}

func TestAPICatalog_RouteMountedWithAPI(t *testing.T) {
	linkset := fetchCatalogLinkset(t, openapiApp(t))
	wantTrue(t, len(linkset) > 0, "missing linkset")
	checkMapKey(t, linkset[0], "service-desc")
}

func TestAPICatalog_NotMountedWithoutAPI(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/api-catalog", "want 404 without entities,")
}

func TestAPICatalog_CustomEntriesWithoutEntities(t *testing.T) {
	linkset := fetchCatalogLinkset(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://example.com"}),
		WithAPICatalog(
			APICatalogEntry{Anchor: "/api/custom", ServiceDesc: "/api/openapi.json", ServiceDoc: "/api", Status: "/healthz", Service: "/api/custom"},
			APICatalogEntry{Anchor: "https://status.example.com/v1", ServiceDesc: "https://status.example.com/openapi.json"},
		),
	))
	wantEq(t, len(linkset), 2)
	checkAnyEq(t, linkset[0]["anchor"], "https://example.com/api/custom")
	checkAnyEq(t, linkset[1]["anchor"], "https://status.example.com/v1")
}

func TestAPICatalog_RejectsInvalidURLs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry APICatalogEntry
	}{
		{"empty anchor", APICatalogEntry{ServiceDesc: "/openapi.json"}},
		{"no link targets", APICatalogEntry{Anchor: "/api"}},
		{"javascript anchor", APICatalogEntry{Anchor: "javascript:alert(1)", ServiceDesc: "/openapi.json"}},
		{"protocol-relative desc", APICatalogEntry{Anchor: "/api", ServiceDesc: "//evil.example/spec"}},
		{"whitespace in status", APICatalogEntry{Anchor: "/api", Status: "/health\nz"}},
		{"empty host https", APICatalogEntry{Anchor: "https://", ServiceDesc: "/openapi.json"}},
		{"empty host http", APICatalogEntry{Anchor: "/api", ServiceDesc: "http://"}},
		{"malformed host bracket", APICatalogEntry{Anchor: "https://[", ServiceDesc: "/openapi.json"}},
		{"port without hostname", APICatalogEntry{Anchor: "https://:8080/api", ServiceDesc: "/openapi.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) { mustPanic(t, func() { WithAPICatalog(tc.entry) }) })
	}
}

func TestAPICatalog_MixedCRUDKeepsDefaultAnchorFirst(t *testing.T) {
	a := openapiApp(t)
	WithConfig(AppConfig{BaseURL: "https://example.com"})(a)
	WithAPICatalog(APICatalogEntry{
		Anchor: "/api/custom", ServiceDesc: "/api/openapi.json", DescType: "application/openapi+json",
		ServiceDoc: "/api/docs", DocType: "text/markdown", Status: "/healthz", StatusType: "application/health+json",
		Service: "/api/custom", ServiceType: "application/vnd.custom+json",
	})(a)
	linkset := fetchCatalogLinkset(t, a)
	wantEq(t, len(linkset), 2)
	wantAnyEq(t, linkset[0]["anchor"], "https://example.com/")
	wantAnyEq(t, linkset[1]["anchor"], "https://example.com/api/custom")
	for rel, wantType := range map[string]string{
		"service-desc": "application/openapi+json", "service-doc": "text/markdown",
		"status": "application/health+json", "service": "application/vnd.custom+json",
	} {
		checkAnyEq(t, linkset[1][rel].([]any)[0].(map[string]any)["type"], wantType)
	}
}

func TestAPICatalog_CustomRootAnchorOverridesDefault(t *testing.T) {
	a := openapiApp(t)
	WithConfig(AppConfig{BaseURL: "https://example.com"})(a)
	WithAPICatalog(APICatalogEntry{Anchor: "/", ServiceDesc: "/custom-openapi.json"})(a)
	linkset := fetchCatalogLinkset(t, a)
	wantEq(t, len(linkset), 1)
	checkAnyEq(t, linkset[0]["service-desc"].([]any)[0].(map[string]any)["href"], "https://example.com/custom-openapi.json")
}

func TestAPICatalog_AcceptsCaseInsensitiveHTTPScheme(t *testing.T) {
	linkset := fetchCatalogLinkset(t, NewApp(WithConfig(AppConfig{BaseURL: "https://example.com"}), WithAPICatalog(APICatalogEntry{Anchor: "/api", ServiceDesc: "HTTPS://api.example.com/openapi.json", ServiceDoc: "HTTP://docs.example.com/api"})))
	wantEq(t, len(linkset), 1)
	checkAnyEq(t, linkset[0]["service-desc"].([]any)[0].(map[string]any)["href"], "HTTPS://api.example.com/openapi.json")
}

func TestMCPServerCard_RouteMountedWithMCP(t *testing.T) {
	a := startedApp(t, NewApp(WithMCP()))
	for _, path := range []string{"/.well-known/mcp/server-card.json", "/mcp/server-card"} {
		rec := getOK(t, a, path)
		checkContains(t, rec.Header().Get("Content-Type"), "application/mcp-server-card+json", path)
		doc := decodeJSON[map[string]any](t, rec)
		for _, k := range []string{"$schema", "name", "version", "description"} {
			checkMapKey(t, doc, k)
		}
		name, _ := doc["name"].(string)
		checkContains(t, name, "/", path)
		remotes, _ := doc["remotes"].([]any)
		checkTrue(t, len(remotes) > 0, path+" missing remotes")
	}
	checkMapKey(t, getOKJSON(t, a, "/.well-known/mcp/catalog.json"), "specVersion")
}

func TestMCPServerCard_NotMountedWithoutMCP(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/mcp/server-card.json", "want 404 without WithMCP,")
}

func TestAgentSkillsIndex_EmptyByDefault(t *testing.T) {
	doc := getOKJSON(t, startedApp(t, NewApp()), "/.well-known/agent-skills/index.json")
	checkMapKey(t, doc, "$schema")
	skills, ok := doc["skills"].([]any)
	wantTruef(t, ok, "skills is %T", doc["skills"])
	checkEq(t, len(skills), 0)
}

func TestAgentSkillsIndex_WithSkills(t *testing.T) {
	a := startedApp(t, NewApp(WithAgentSkills([]AgentSkillEntry{{Name: "code-review", Description: "Review code.", URL: "/.well-known/agent-skills/code-review/SKILL.md", Digest: "sha256:abc"}})))
	skills, _ := getOKJSON(t, a, "/.well-known/agent-skills/index.json")["skills"].([]any)
	wantEq(t, len(skills), 1)
	checkAnyEq(t, skills[0].(map[string]any)["type"], "skill-md")
}

func TestOAuthAuthorizationServer(t *testing.T) {
	a := startedApp(t, NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://auth.example", AuthorizationEndpoint: "https://auth.example/authorize", TokenEndpoint: "https://auth.example/token", ScopesSupported: []string{"openid", "read"}})))
	doc := getOKJSON(t, a, "/.well-known/oauth-authorization-server")
	checkAnyEq(t, doc["issuer"], "https://auth.example")
	checkAnyEq(t, doc["token_endpoint"], "https://auth.example/token")
}

func TestOAuthAuthorizationServer_NotMountedByDefault(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/oauth-authorization-server", "want 404 by default,")
}

func TestAgentSkillsOptionOwnsEntries(t *testing.T) {
	skills := []AgentSkillEntry{{Name: "initial"}}
	app := NewApp(WithAgentSkills(skills))
	skills[0].Name = "later"
	rec := httptest.NewRecorder()
	app.handleAgentSkillsIndex(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	doc := decodeJSON[struct{ Skills []AgentSkillEntry }](t, rec)
	wantFalsef(t, len(doc.Skills) != 1 || doc.Skills[0].Name != "initial", "agent skills = %#v", doc.Skills)
}

func TestOAuthAuthorizationServerOptionOwnsCapabilities(t *testing.T) {
	scopes := []string{"profile"}
	app := NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://issuer.example", ScopesSupported: scopes}))
	scopes[0] = "changed"
	wantEq(t, app.oauthAuthServer.ScopesSupported[0], "profile")
}
