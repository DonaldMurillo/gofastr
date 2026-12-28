package uihost

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
)

//go:fix inline
func boolp(b bool) *bool { return new(b) }

// newAgentReadyHost builds a standalone UIHost with the given options,
// mirroring the seed_test harness.
func newAgentReadyHost(opts ...Option) *UIHost {
	a := app.NewApp("agentready-test")
	return New(a, opts...)
}

func getBody(t *testing.T, url string) (string, *http.Response) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	b, _ := io.ReadAll(resp.Body)
	return string(b), resp
}

// ── /llms.txt ──────────────────────────────────────────────────────

func TestLLMsTxt_RenderStructure(t *testing.T) {
	cfg := &llmsCfg{
		title:   "My App",
		summary: "A thing that does stuff.",
		sections: []LLMsTxtSection{
			{Title: "Docs", Links: []LLMsTxtLink{
				{Name: "Guide", URL: "https://x/guide.md", Notes: "start here"},
				{Name: "API", URL: "https://x/api.md"},
			}},
			{Title: "Optional", Links: []LLMsTxtLink{
				{Name: "Extras", URL: "https://x/extra.md"},
			}},
		},
	}
	out := renderLLMsTxt(cfg, newAgentReadyHost())
	if !strings.HasPrefix(out, "# My App\n") {
		t.Errorf("missing H1 title:\n%s", out)
	}
	if !strings.Contains(out, "> A thing that does stuff.") {
		t.Errorf("missing blockquote summary:\n%s", out)
	}
	if !strings.Contains(out, "## Docs\n") || !strings.Contains(out, "## Optional\n") {
		t.Errorf("missing H2 sections:\n%s", out)
	}
	if !strings.Contains(out, "- [Guide](https://x/guide.md): start here") {
		t.Errorf("missing link with notes:\n%s", out)
	}
	if !strings.Contains(out, "- [API](https://x/api.md)") {
		t.Errorf("missing link without notes:\n%s", out)
	}
}

func TestLLMsTxt_HTTP(t *testing.T) {
	ds := newAgentReadyHost(WithLLMsTxt("Site", "lede",
		[]LLMsTxtSection{{Title: "Docs", Links: []LLMsTxtLink{{Name: "A", URL: "/a.md"}}}}))
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)

	body, resp := getBody(t, srv.URL+"/llms.txt")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type %q want text/plain", ct)
	}
	if !strings.Contains(body, "# Site") || !strings.Contains(body, "- [A](/a.md)") {
		t.Errorf("unexpected llms.txt body:\n%s", body)
	}
}

func TestLLMsTxt_NotConfigured404(t *testing.T) {
	ds := newAgentReadyHost() // no WithLLMsTxt
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)
	if _, resp := getBody(t, srv.URL+"/llms.txt"); resp.StatusCode != 404 {
		t.Errorf("want 404, got %d", resp.StatusCode)
	}
}

// ── /llms-full.txt ─────────────────────────────────────────────────

func TestLLMsFullTxt_HTTP(t *testing.T) {
	ds := newAgentReadyHost(WithLLMsFullTxt("# Everything\n\ncorpus body\n"))
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)

	body, resp := getBody(t, srv.URL+"/llms-full.txt")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type %q want text/plain", ct)
	}
	if body != "# Everything\n\ncorpus body\n" {
		t.Errorf("content not served verbatim:\n%s", body)
	}
}

func TestLLMsFullTxt_NotConfigured404(t *testing.T) {
	ds := newAgentReadyHost(WithLLMsTxt("T", "s", nil)) // index tier only
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)
	if _, resp := getBody(t, srv.URL+"/llms-full.txt"); resp.StatusCode != 404 {
		t.Errorf("want 404, got %d", resp.StatusCode)
	}
}

func TestLLMsFullTxt_Bundle(t *testing.T) {
	ds := newAgentReadyHost(WithAgentReady(AgentReadyConfig{
		Title:    "Site",
		FullText: "# Full docs\n",
	}))
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)

	if body, resp := getBody(t, srv.URL+"/llms-full.txt"); resp.StatusCode != 200 || body != "# Full docs\n" {
		t.Errorf("bundle FullText: status %d body %q", resp.StatusCode, body)
	}
	// The index tier still serves alongside it.
	if body, resp := getBody(t, srv.URL+"/llms.txt"); resp.StatusCode != 200 || !strings.Contains(body, "# Site") {
		t.Errorf("index tier missing: status %d body %q", resp.StatusCode, body)
	}
}

func TestLLMsFullTxtFuncWinsOverText(t *testing.T) {
	built := 0
	lazy := func() string { built++; return "# Lazy\n" }
	for name, opts := range map[string][]Option{
		"one bundle":           {WithAgentReady(AgentReadyConfig{FullText: "# Eager\n", FullTextFunc: lazy})},
		"merged over a bundle": {WithAgentReady(AgentReadyConfig{FullText: "# Old\n"}), WithAgentReady(AgentReadyConfig{FullText: "# Eager\n", FullTextFunc: lazy})},
		"set after text":       {WithLLMsFullTxt("# Eager\n"), WithAgentReady(AgentReadyConfig{FullTextFunc: lazy})},
	} {
		built = 0
		srv := httptest.NewServer(newAgentReadyHost(opts...))
		t.Cleanup(srv.Close)
		for range 2 {
			if body, resp := getBody(t, srv.URL+"/llms-full.txt"); resp.StatusCode != 200 || body != "# Lazy\n" {
				t.Errorf("%s: status %d body %q, want the FullTextFunc text", name, resp.StatusCode, body)
			}
		}
		if built != 1 {
			t.Errorf("%s: FullTextFunc ran %d times, want 1", name, built)
		}
	}
	srv := httptest.NewServer(newAgentReadyHost(WithAgentReady(AgentReadyConfig{FullTextFunc: lazy}), WithAgentReady(AgentReadyConfig{FullText: "# Later\n"})))
	t.Cleanup(srv.Close)
	if body, _ := getBody(t, srv.URL+"/llms-full.txt"); body != "# Later\n" {
		t.Errorf("a later bundle's FullText: body %q, want it to replace the earlier FullTextFunc", body)
	}
}

// ── A2A agent card ─────────────────────────────────────────────────

func TestAgentCard_JSON(t *testing.T) {
	doc := buildAgentCard(&AgentCardConfig{
		Name:        "Acme Agent",
		Description: "does things",
		Version:     "2.0.0",
		URL:         "https://acme.example/agent",
		MCPEndpoint: "/mcp",
	}, "https://acme.example")
	if doc["name"] != "Acme Agent" {
		t.Errorf("name: %v", doc["name"])
	}
	if doc["version"] != "2.0.0" {
		t.Errorf("version: %v", doc["version"])
	}
	// v1.0 has NO top-level url. The service endpoint lives ONLY in
	// supportedInterfaces[].url (camelCase per ADR-001).
	if _, ok := doc["url"]; ok {
		t.Errorf("card must not carry a top-level url in v1.0: %v", doc["url"])
	}
	ifaces, ok := doc["supportedInterfaces"].([]map[string]any)
	if !ok || len(ifaces) != 1 {
		t.Fatalf("supportedInterfaces missing/wrong: %v", doc["supportedInterfaces"])
	}
	if ifaces[0]["url"] != "https://acme.example/mcp" {
		t.Errorf("interface url = %v, want https://acme.example/mcp (baseURL + MCPEndpoint)", ifaces[0]["url"])
	}
	if ifaces[0]["protocolBinding"] != "JSONRPC" {
		t.Errorf("protocolBinding = %v, want JSONRPC", ifaces[0]["protocolBinding"])
	}
	// camelCase keys (snake_case would be dropped by a ProtoJSON decoder).
	caps, _ := doc["capabilities"].(map[string]bool)
	if _, ok := caps["pushNotifications"]; !ok {
		t.Errorf("capabilities must use camelCase pushNotifications: %v", caps)
	}
	if _, ok := doc["defaultInputModes"]; !ok {
		t.Errorf("missing camelCase defaultInputModes: %v", doc["defaultInputModes"])
	}
	skills, ok := doc["skills"].([]AgentSkill)
	if !ok || len(skills) != 1 || skills[0].ID != "mcp" {
		t.Errorf("expected single derived mcp skill, got %v", doc["skills"])
	}
}

// A2AEndpoint redirects the card's JSON-RPC interface at the A2A task
// exchange and forces the streaming/push capabilities on (the exchange
// supports both by construction; the config's false/false must not
// survive).
func TestAgentCard_A2AEndpoint(t *testing.T) {
	doc := buildAgentCard(&AgentCardConfig{
		Name:        "Acme Agent",
		MCPEndpoint: "/mcp",
		A2AEndpoint: "/a2a",
		Skills:      []AgentSkill{{ID: "entity.notes", Name: "Notes records"}},
	}, "https://acme.example")
	ifaces, ok := doc["supportedInterfaces"].([]map[string]any)
	if !ok || len(ifaces) != 1 {
		t.Fatalf("supportedInterfaces missing/wrong: %v", doc["supportedInterfaces"])
	}
	if ifaces[0]["url"] != "https://acme.example/a2a" {
		t.Errorf("interface url = %v, want https://acme.example/a2a (baseURL + A2AEndpoint, overriding MCPEndpoint)", ifaces[0]["url"])
	}
	if ifaces[0]["protocolBinding"] != "JSONRPC" || ifaces[0]["protocolVersion"] != "1.0" {
		t.Errorf("interface binding/version = %v/%v, want JSONRPC/1.0", ifaces[0]["protocolBinding"], ifaces[0]["protocolVersion"])
	}
	caps, _ := doc["capabilities"].(map[string]bool)
	if !caps["streaming"] || !caps["pushNotifications"] {
		t.Errorf("A2AEndpoint must force streaming + pushNotifications true, got %v", caps)
	}
}

// An empty A2AEndpoint must leave the card byte-identical: the field's
// zero value changes nothing. Pinned by marshaling the card built with
// and without the field set to "".
func TestAgentCard_EmptyA2AEndpointIsByteIdentical(t *testing.T) {
	base := AgentCardConfig{
		Name:        "Acme Agent",
		Description: "does things",
		Version:     "2.0.0",
		URL:         "https://acme.example/agent",
		MCPEndpoint: "/mcp",
		Streaming:   false, PushNotifications: false,
	}
	without := buildAgentCard(&base, "https://acme.example")
	base.A2AEndpoint = ""
	withEmpty := buildAgentCard(&base, "https://acme.example")

	a, _ := json.Marshal(without)
	b, _ := json.Marshal(withEmpty)
	if !bytes.Equal(a, b) {
		t.Fatalf("empty A2AEndpoint changed the card:\nwithout: %s\nwith:    %s", a, b)
	}
	// And the MCP-endpoint shape itself is unchanged: the MCP url stays
	// the interface, the capability flags stay the config's own.
	ifaces, _ := without["supportedInterfaces"].([]map[string]any)
	if ifaces[0]["url"] != "https://acme.example/mcp" {
		t.Errorf("MCP card interface url = %v, want baseURL + MCPEndpoint", ifaces[0]["url"])
	}
	caps, _ := without["capabilities"].(map[string]bool)
	if caps["streaming"] || caps["pushNotifications"] {
		t.Errorf("MCP card capabilities must stay the config's false/false, got %v", caps)
	}
}

// A card with A2AEndpoint set but no skills gets [] (never the derived
// "mcp" skill, which would advertise an endpoint the card does not
// list): the default mcp skill still requires MCPEndpoint.
func TestAgentCard_A2AEndpointAloneYieldsEmptySkills(t *testing.T) {
	doc := buildAgentCard(&AgentCardConfig{Name: "X", A2AEndpoint: "/a2a"}, "https://acme.example")
	skills, ok := doc["skills"].([]AgentSkill)
	if !ok || len(skills) != 0 {
		t.Fatalf("skills = %v, want [] when A2AEndpoint set, Skills empty, MCPEndpoint empty", doc["skills"])
	}
	// With MCPEndpoint also set, the derived mcp skill survives: MCP
	// tools remain reachable even when the card's interface is A2A.
	doc = buildAgentCard(&AgentCardConfig{Name: "X", A2AEndpoint: "/a2a", MCPEndpoint: "/mcp"}, "https://acme.example")
	skills, _ = doc["skills"].([]AgentSkill)
	if len(skills) != 1 || skills[0].ID != "mcp" {
		t.Fatalf("skills = %v, want the derived mcp skill when MCPEndpoint is set", doc["skills"])
	}
}

func TestAgentCard_HTTPServesOnlyTheCardPath(t *testing.T) {
	ds := newAgentReadyHost(WithAgentCard(AgentCardConfig{
		Name: "X", Description: "d", MCPEndpoint: "/mcp",
	}))
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)

	for _, path := range []string{"/.well-known/agent-card.json"} {
		body, resp := getBody(t, srv.URL+path)
		if resp.StatusCode != 200 {
			t.Errorf("%s: status %d", path, resp.StatusCode)
			continue
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%s: Content-Type %q", path, ct)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			t.Errorf("%s: invalid JSON: %v", path, err)
			continue
		}
		if doc["name"] != "X" {
			t.Errorf("%s: name %v", path, doc["name"])
		}
	}
	// The pre-1.0 A2A path /.well-known/agent.json is not served.
	if _, resp := getBody(t, srv.URL+"/.well-known/agent.json"); resp.StatusCode == 200 {
		t.Errorf("/.well-known/agent.json: status 200, want it unserved")
	}
}

// ── AI-bot-aware robots ────────────────────────────────────────────

func TestRobots_AIBotBlock(t *testing.T) {
	// allowAIBots merges into the robots config regardless of option order.
	ds := newAgentReadyHost(
		WithRobots(RobotsConfig{}),
		WithAgentReady(AgentReadyConfig{AllowAIBots: new(true)}),
	)
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)

	body, resp := getBody(t, srv.URL+"/robots.txt")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, want := range []string{"User-agent: GPTBot", "User-agent: ClaudeBot", "Allow: /"} {
		if !strings.Contains(body, want) {
			t.Errorf("robots missing %q:\n%s", want, body)
		}
	}
}

// TestRobots_AIBotAllow_InheritsHostDisallow pins the fix for the
// shadowing bug found in adversarial review: a standalone Allow:/
// group per AI bot used to make GPTBot/ClaudeBot ignore the host's
// path-specific Disallow rules (RFC 9309 applies only a crawler's
// most-specific group). The bots must now be members of the main
// group so they inherit the exclusions.
func TestRobots_AIBotAllow_InheritsHostDisallow(t *testing.T) {
	ds := newAgentReadyHost(
		WithRobots(RobotsConfig{Disallow: []string{"/__gofastr/", "/private"}}),
		WithAgentReady(AgentReadyConfig{AllowAIBots: new(true)}),
	)
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)
	body, _ := getBody(t, srv.URL+"/robots.txt")

	gpt := strings.Index(body, "User-agent: GPTBot")
	if gpt < 0 {
		t.Fatal("GPTBot missing from robots.txt")
	}
	rest := body[gpt:]
	before, _, ok := strings.Cut(rest, "Disallow: /__gofastr/")
	if !ok {
		t.Fatalf("GPTBot does not inherit the host Disallow (shadowing bug):\n%s", body)
	}
	// A blank line between GPTBot and the Disallow would mean a separate
	// group, the shadowing bug. Same group = only User-agent lines between.
	if strings.Contains(before, "\n\n") {
		t.Errorf("blank line splits GPTBot into its own group (shadowing):\n%s", body)
	}
}
func TestRobots_AIBotDeny(t *testing.T) {
	ds := newAgentReadyHost(
		WithRobots(RobotsConfig{}),
		WithAgentReady(AgentReadyConfig{AllowAIBots: new(false)}),
	)
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)
	body, _ := getBody(t, srv.URL+"/robots.txt")
	if !strings.Contains(body, "User-agent: GPTBot\nDisallow: /") {
		t.Errorf("deny rule missing:\n%s", body)
	}
}

func TestRobots_ContentSignal(t *testing.T) {
	ds := newAgentReadyHost(
		WithRobots(RobotsConfig{}),
		WithAgentReady(AgentReadyConfig{ContentSignals: "ai-train=no, search=yes, ai-input=yes"}),
	)
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)
	body, _ := getBody(t, srv.URL+"/robots.txt")
	if !strings.Contains(body, "Content-Signal: ai-train=no, search=yes, ai-input=yes") {
		t.Errorf("Content-Signal directive missing:\n%s", body)
	}
}

// ── Link headers ───────────────────────────────────────────────────

func TestWriteAgentLinkHeaders(t *testing.T) {
	ds := newAgentReadyHost(
		WithSitemap(SitemapConfig{BaseURL: "https://ex.com"}),
		WithAgentReady(AgentReadyConfig{
			Title:           "T",
			Summary:         "s",
			OpenAPIEndpoint: "/openapi.json",
			AgentCard:       &AgentCardConfig{Name: "N", MCPEndpoint: "/mcp"},
		}),
	)
	req := httptest.NewRequest(http.MethodGet, "/any", nil)
	rec := httptest.NewRecorder()
	ds.writeAgentLinkHeaders(req.Context(), rec, req)
	link := rec.Header().Get("Link")
	for _, want := range []string{
		`rel="sitemap"`, `rel="llms-txt"`, `rel="agent-card"`, `rel="service"`, `rel="service-desc"`,
		`https://ex.com/sitemap.xml`, `https://ex.com/llms.txt`,
		`https://ex.com/.well-known/agent-card.json`, `https://ex.com/mcp`,
		`https://ex.com/openapi.json`,
	} {
		if !strings.Contains(link, want) {
			t.Errorf("Link missing %q:\n%s", want, link)
		}
	}
}

// ── markdown negotiation helpers ───────────────────────────────────

func TestAcceptsMarkdown(t *testing.T) {
	cases := map[string]bool{
		"text/markdown":                 true,
		"text/markdown; charset=utf-8":  true,
		"text/html, text/markdown, */*": true,
		"application/json":              false,
		"":                              false,
		"text/html":                     false,
	}
	for accept, want := range cases {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept", accept)
		if got := acceptsMarkdown(req); got != want {
			t.Errorf("acceptsMarkdown(%q) = %v, want %v", accept, got, want)
		}
	}
}

func TestMarkdownAlternate(t *testing.T) {
	cases := map[string]string{
		"/":          "/llm.md",
		"":           "/llm.md",
		"/docs":      "/docs/llm.md",
		"/docs/sub/": "/docs/sub/llm.md",
	}
	for in, want := range cases {
		if got := markdownAlternate(in); got != want {
			t.Errorf("markdownAlternate(%q) = %q, want %q", in, got, want)
		}
	}
}

// mdPageScreen is a minimal Component for markdown-negotiation tests:
// it only needs to resolve via Router.Resolve; ScreenLLMMD derives
// markdown from screen metadata, not Render().
type mdPageScreen struct{}

func (mdPageScreen) Load(context.Context) error            { return nil }
func (mdPageScreen) Render() render.HTML                   { return "" }
func (mdPageScreen) RenderCtx(context.Context) render.HTML { return "" }

// ── Gap: markdown content negotiation end-to-end ───────────────────

func TestMarkdownNegotiation_EndToEnd(t *testing.T) {
	a := app.NewApp("md-neg-test")
	a.RegisterScreen(app.NewScreen("/", &mdPageScreen{}).WithTitle("Home"), nil)
	ds := New(a,
		WithPublicLLMMD(),
		WithMarkdownNegotiation(),
	)
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		name   string
		accept []string
		want   string
	}{
		{"markdown only", []string{"text/markdown"}, "text/markdown"},
		{"markdown variant", []string{"text/markdown; variant=GFM"}, "text/markdown"},
		{"markdown charset and variant", []string{"text/markdown; charset=UTF-8; variant=CommonMark;q=0.8, text/html;q=0.5"}, "text/markdown"},
		{"lower weight markdown variant", []string{"text/markdown; variant=GFM;q=0.1, text/html"}, "text/html"},
		{"HTML preferred", []string{"text/html;q=1, text/markdown;q=0.1"}, "text/html"},
		{"markdown preferred", []string{"text/markdown;q=0.9, text/html;q=0.1"}, "text/markdown"},
		{"implicit HTML weight", []string{"text/markdown;q=0.1, text/html"}, "text/html"},
		{"equal weights", []string{"text/html, text/markdown"}, "text/markdown"},
		{"separate header lines", []string{"text/markdown;q=0.1", "text/html"}, "text/html"},
		{"wildcard prefers HTML", []string{"text/markdown;q=0.1, text/*;q=0.9"}, "text/html"},
		{"exact HTML overrides wildcard", []string{"text/html;q=0, text/*;charset=utf-8, text/markdown;q=0.1"}, "text/markdown"},
		{"more specific charset", []string{`text/html, text/html;charset="utf-8";q=0.2, text/markdown;q=0.5`}, "text/markdown"},
		{"quoted comma is not a separator", []string{`application/json;p="a, text/html;q=1, b", text/markdown;q=0.5`}, "text/markdown"},
		{"invalid markdown weight", []string{"text/markdown;q=NaN, text/html"}, "text/html"},
		{"wildcard alone", []string{"*/*"}, "text/html"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range tc.accept {
				req.Header.Add("Accept", value)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, tc.want+";") {
				t.Fatalf("Accept %q → Content-Type %q, want %s", tc.accept, ct, tc.want)
			}
		})
	}
}

func TestMarkdownNegotiation_NoAcceptHeaderIsHTML(t *testing.T) {
	// A normal request (no Accept: text/markdown) must still get HTML.
	a := app.NewApp("md-neg-test2")
	a.RegisterScreen(app.NewScreen("/", &mdPageScreen{}).WithTitle("Home"), nil)
	ds := New(a, WithPublicLLMMD(), WithMarkdownNegotiation())
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("no Accept header → Content-Type %q, want text/html", ct)
	}
}

// App.NoLLMMD turns off every page doc, the negotiated one included: the
// request gets the HTML page.
func TestNegotiationHonorsAppNoLLMMD(t *testing.T) {
	a := app.NewApp("md-neg-off")
	a.NoLLMMD = true
	a.RegisterScreen(app.NewScreen("/", &mdPageScreen{}).WithTitle("Home"), nil)
	srv := httptest.NewServer(New(a, WithPublicLLMMD(), WithMarkdownNegotiation()))
	t.Cleanup(srv.Close)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	req.Header.Set("Accept", "text/markdown")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("NoLLMMD app, Accept: text/markdown → Content-Type %q, want text/html", ct)
	}
}

// ── Gap: default llms.txt section links /llm-pages.md when public ──

func TestDefaultLLMsSections_LLMMDPublic(t *testing.T) {
	ds := newAgentReadyHost(WithPublicLLMMD(), WithLLMsTxt("T", "s", nil))
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)
	body, _ := getBody(t, srv.URL+"/llms.txt")
	if !strings.Contains(body, "## Docs") || !strings.Contains(body, "/llm-pages.md") {
		t.Errorf("default llms.txt should link /llm-pages.md index:\n%s", body)
	}
}

func TestDefaultLLMsSections_NoneWhenPrivate(t *testing.T) {
	// Without WithPublicLLMMD there are no default links, only title+summary.
	ds := newAgentReadyHost(WithLLMsTxt("T", "s", nil))
	out := renderLLMsTxt(&llmsCfg{title: "T", summary: "s"}, ds)
	if strings.Contains(out, "## ") {
		t.Errorf("no sections expected without public llm.md:\n%s", out)
	}
}

// App.NoLLMMD leaves /llm-pages.md unmounted, so llms.txt never links it.
func TestLLMsTxtSkipsDisabledIndex(t *testing.T) {
	a := app.NewApp("llms-off")
	a.NoLLMMD = true
	ds := New(a, WithPublicLLMMD(), WithLLMsTxt("T", "s", nil))
	if out := renderLLMsTxt(&llmsCfg{title: "T", summary: "s"}, ds); strings.Contains(out, "/llm-pages.md") {
		t.Errorf("NoLLMMD app's llms.txt links the unmounted index:\n%s", out)
	}
}

// The markdown alternate in the Link header names a doc that is served:
// none for an app or a screen that opts out with NoLLMMD.
func TestLinkAlternateSkipsNoLLMMD(t *testing.T) {
	link := func(appOff bool, path string) string {
		a := app.NewApp("link-off")
		a.NoLLMMD = appOff
		a.SetDefaultLayout(bareLayout("main"))
		a.RegisterScreen(app.NewScreen("/on", &plainComp{}).WithTitle("On"), nil)
		off := app.NewScreen("/off", &plainComp{}).WithTitle("Off")
		off.NoLLMMD = true
		a.RegisterScreen(off, nil)
		host := New(a, WithPublicLLMMD(),
			WithAgentReady(AgentReadyConfig{AgentCard: &AgentCardConfig{Name: "X", MCPEndpoint: "/mcp"}}))
		rec := httptest.NewRecorder()
		host.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("setup: %s answered %d", path, rec.Code)
		}
		return rec.Header().Get("Link")
	}
	if l := link(false, "/on"); !strings.Contains(l, "/on/llm.md") {
		t.Fatalf("control: /on should advertise its doc, Link=%q", l)
	}
	if l := link(false, "/off"); strings.Contains(l, "llm.md") {
		t.Errorf("NoLLMMD screen advertises a doc: Link=%q", l)
	}
	if l := link(true, "/on"); strings.Contains(l, "llm.md") {
		t.Errorf("NoLLMMD app advertises a doc: Link=%q", l)
	}
}

// ── Gap: WithAgentReady bundle default-resolution ───────────────────

func TestWithAgentReady_BundleDefaults(t *testing.T) {
	// Title set → llms + card on; linkHeaders defaults true; contentNeg false.
	ds := newAgentReadyHost(WithAgentReady(AgentReadyConfig{Title: "X", Summary: "y"}))
	if ds.agentReady == nil {
		t.Fatal("bundle left agentReady nil")
	}
	if ds.agentReady.llms == nil {
		t.Error("Title set should turn on llms")
	}
	if ds.agentReady.card == nil {
		t.Error("Title set should turn on a derived card")
	}
	if !ds.agentReady.linkHeaders {
		t.Error("linkHeaders should default true in the bundle")
	}
	if ds.agentReady.contentNeg {
		t.Error("contentNeg should default false")
	}
}

func TestWithAgentReady_ZeroValueIsNoOp(t *testing.T) {
	ds := newAgentReadyHost(WithAgentReady(AgentReadyConfig{}))
	if ds.agentReady != nil {
		t.Error("zero-value AgentReadyConfig should be a no-op (agentReady nil)")
	}
}

// TestWithAgentReady_MergesGranular pins the merge contract: WithAgentReady
// composes with granular options regardless of order rather than clobbering
// the config they installed. Both orderings must preserve every field.
func TestWithAgentReady_MergesGranular(t *testing.T) {
	bundle := WithAgentReady(AgentReadyConfig{Title: "X", Summary: "y"})

	t.Run("granular before bundle survives", func(t *testing.T) {
		ds := newAgentReadyHost(WithMarkdownNegotiation(), bundle)
		if ds.agentReady == nil || !ds.agentReady.contentNeg {
			t.Fatal("WithMarkdownNegotiation set before the bundle was clobbered")
		}
		if ds.agentReady.llms == nil || ds.agentReady.card == nil {
			t.Error("bundle fields (llms/card) should still be installed")
		}
	})

	t.Run("granular after bundle survives", func(t *testing.T) {
		ds := newAgentReadyHost(bundle, WithMarkdownNegotiation())
		if ds.agentReady == nil || !ds.agentReady.contentNeg {
			t.Fatal("WithMarkdownNegotiation set after the bundle was lost")
		}
		if ds.agentReady.llms == nil {
			t.Error("bundle llms should survive the later granular option")
		}
	})

	t.Run("granular card preserved when bundle omits one", func(t *testing.T) {
		// A bundle with no Title derives no card, so a card installed by
		// WithAgentCard before it must survive the merge.
		ds := newAgentReadyHost(
			WithAgentCard(AgentCardConfig{Name: "Granular"}),
			WithAgentReady(AgentReadyConfig{ContentSignals: "search=yes"}),
		)
		if ds.agentReady == nil || ds.agentReady.card == nil {
			t.Fatal("granular card clobbered by a bundle that derives none")
		}
		if ds.agentReady.card.Name != "Granular" {
			t.Errorf("card.Name = %q, want preserved %q", ds.agentReady.card.Name, "Granular")
		}
		if ds.agentReady.contentSignals != "search=yes" {
			t.Error("bundle contentSignals should still be applied")
		}
	})
}

// ── Gap: resolveBaseURL three-branch resolution ────────────────────

func TestResolveBaseURL(t *testing.T) {
	// Branch 1: WithAgentReady BaseURL wins.
	ds := newAgentReadyHost(
		WithAgentReady(AgentReadyConfig{BaseURL: "https://ar.example"}),
		WithSitemap(SitemapConfig{BaseURL: "https://sm.example"}),
	)
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	if got := ds.resolveBaseURL(req); got != "https://ar.example" {
		t.Errorf("agentReady base: got %q", got)
	}

	// Branch 2: falls back to sitemap BaseURL when agentReady base unset.
	ds2 := newAgentReadyHost(
		WithAgentReady(AgentReadyConfig{}),
		WithSitemap(SitemapConfig{BaseURL: "https://sm.example"}),
	)
	// AgentReadyConfig{} is a no-op (agentReady nil), so resolveBaseURL
	// must consult the sitemap base.
	if got := ds2.resolveBaseURL(req); got != "https://sm.example" {
		t.Errorf("sitemap base fallback: got %q", got)
	}

	// Branch 3: neither set → per-request scheme + Host.
	ds3 := newAgentReadyHost()
	req3 := httptest.NewRequest(http.MethodGet, "https://req.example/x", nil)
	if got := ds3.resolveBaseURL(req3); got != "https://req.example" {
		t.Errorf("per-request: got %q", got)
	}
}
