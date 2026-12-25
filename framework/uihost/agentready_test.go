package uihost

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/jcs"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

func newAgentReadyHost(opts ...Option) *UIHost {
	return New(app.NewApp("agentready-test"), opts...)
}

func getBody(t *testing.T, rawURL string) (string, *http.Response) {
	t.Helper()
	resp, err := http.Get(rawURL)
	wantNoErr(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	b, _ := io.ReadAll(resp.Body)
	return string(b), resp
}

type isoScreen struct{}

func (isoScreen) Load(context.Context) error { return nil }
func (isoScreen) Render() render.HTML {
	return render.HTML("<html><head><title>Home</title></head><body><h1>Home</h1></body></html>")
}
func (s isoScreen) RenderCtx(context.Context) render.HTML { return s.Render() }

func newISOHost(opts ...Option) *UIHost {
	a := app.NewApp("isagentic-uihost")
	a.RegisterScreen(app.NewScreen("/", &isoScreen{}).WithTitle("Home"), nil)
	return New(a, opts...)
}

func doGet(ds *UIHost, path, accept string) *httptest.ResponseRecorder {
	if accept != "" {
		return get(ds, path, "Accept", accept)
	}
	return get(ds, path)
}

func varyHasAccept(rec *httptest.ResponseRecorder) bool {
	return varyHas(rec.Header(), "Accept")
}

func getAccept(h http.Handler, path string, accepts ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for _, a := range accepts {
		req.Header.Add("Accept", a)
	}
	return serveReq(h, req)
}

func getWithHost(h http.Handler, path, host string, hdrs ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = host
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Add(hdrs[i], hdrs[i+1])
	}
	return serveReq(h, req)
}

func signingMountPanic(opts ...Option) (panicVal any) {
	ds := newAgentReadyHost(opts...)
	defer func() { panicVal = recover() }()
	ds.Mount(router.New())
	return nil
}

func signedCardOpt(baseURL string, keys ...AgentCardSigningKey) Option {
	return WithAgentReady(AgentReadyConfig{
		BaseURL:   baseURL,
		AgentCard: &AgentCardConfig{Name: "Signed Agent", Description: "d", MCPEndpoint: "/mcp", SigningKeys: keys},
	})
}

func mustSignHost(t *testing.T, baseURL string, keys ...AgentCardSigningKey) (*httptest.Server, map[string]crypto.Signer) {
	t.Helper()
	signers := map[string]crypto.Signer{}
	for _, k := range keys {
		signers[k.KeyID] = k.Signer
	}
	return newStaticServer(t, newAgentReadyHost(signedCardOpt(baseURL, keys...))), signers
}

func fixedEd25519(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	sum := sha256.Sum256([]byte("gofastr a2a card signing fixture"))
	return ed25519.NewKeyFromSeed(sum[:])
}

func newECKey(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(curve, rand.Reader)
	wantNoErr(t, err)
	return k
}

func decodeB64URL(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	wantNoErr(t, err)
	return b
}

func readJSONFile(t *testing.T, path string, into any) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	wantNoErr(t, err)
	if into != nil {
		mustUnmarshalJSON(t, raw, into)
	}
	return raw
}

// --- /llms.txt and /llms-full.txt ---

func TestLLMsTxt_RenderStructure(t *testing.T) {
	cfg := &llmsCfg{
		title: "My App", summary: "A thing that does stuff.",
		sections: []LLMsTxtSection{
			{Title: "Docs", Links: []LLMsTxtLink{
				{Name: "Guide", URL: "https://x/guide.md", Notes: "start here"},
				{Name: "API", URL: "https://x/api.md"},
			}},
			{Title: "Optional", Links: []LLMsTxtLink{{Name: "Extras", URL: "https://x/extra.md"}}},
		},
	}
	out := renderLLMsTxt(cfg, newAgentReadyHost())
	wantPrefix(t, out, "# My App\n", "llms.txt")
	wantContains(t, out, "> A thing that does stuff.", "## Docs\n", "## Optional\n",
		"- [Guide](https://x/guide.md): start here", "- [API](https://x/api.md)")
}

func TestLLMsTxt_HTTP(t *testing.T) {
	ds := newAgentReadyHost(WithLLMsTxt("Site", "lede", []LLMsTxtSection{{Title: "Docs", Links: []LLMsTxtLink{{Name: "A", URL: "/a.md"}}}}))
	rec := get(ds, "/llms.txt")
	wantStatus(t, rec, http.StatusOK)
	wantHeaderContains(t, rec, "Content-Type", "text/plain")
	wantContains(t, rec.Body.String(), "# Site", "- [A](/a.md)")
}

func TestLLMsTxt_NotConfigured404(t *testing.T) {
	wantStatus(t, get(newAgentReadyHost(), "/llms.txt"), http.StatusNotFound)
}

func TestLLMsFullTxt_HTTP(t *testing.T) {
	rec := get(newAgentReadyHost(WithLLMsFullTxt("# Everything\n\ncorpus body\n")), "/llms-full.txt")
	wantStatus(t, rec, http.StatusOK)
	wantHeaderContains(t, rec, "Content-Type", "text/plain")
	wantEqual(t, rec.Body.String(), "# Everything\n\ncorpus body\n", "llms-full.txt")
}

func TestLLMsFullTxt_NotConfigured404(t *testing.T) {
	wantStatus(t, get(newAgentReadyHost(WithLLMsTxt("T", "s", nil)), "/llms-full.txt"), http.StatusNotFound)
}

func TestLLMsFullTxt_Bundle(t *testing.T) {
	ds := newAgentReadyHost(WithAgentReady(AgentReadyConfig{Title: "Site", FullText: "# Full docs\n"}))
	wantEqual(t, getOK(t, ds, "/llms-full.txt"), "# Full docs\n", "llms-full.txt")
	wantContains(t, getOK(t, ds, "/llms.txt"), "# Site")
}

func TestDefaultLLMsSections_LLMMDPublic(t *testing.T) {
	wantContains(t, getOK(t, newAgentReadyHost(WithPublicLLMMD(), WithLLMsTxt("T", "s", nil)), "/llms.txt"), "## Docs", "/llm-pages.md")
}

func TestDefaultLLMsSections_NoneWhenPrivate(t *testing.T) {
	wantAbsent(t, renderLLMsTxt(&llmsCfg{title: "T", summary: "s"}, newAgentReadyHost(WithLLMsTxt("T", "s", nil))), "## ")
}

func TestLLMsTxtSkipsDisabledIndex(t *testing.T) {
	a := app.NewApp("llms-off")
	a.NoLLMMD = true
	wantAbsent(t, renderLLMsTxt(&llmsCfg{title: "T", summary: "s"}, New(a, WithPublicLLMMD(), WithLLMsTxt("T", "s", nil))), "/llm-pages.md")
}

func TestLLMsTxt_WhenToUseSection(t *testing.T) {
	ds := newISOHost(WithAgentReady(AgentReadyConfig{Title: "Svc", WhenToUse: "Reach for this service when you need barcodes generated."}))
	wantContains(t, getOK(t, ds, "/llms.txt"), "## When to use", "Reach for this service when you need barcodes generated.")
}

func TestLLMsTxt_CLISection(t *testing.T) {
	ds := newISOHost(WithAgentReady(AgentReadyConfig{
		Title: "Svc", CLI: &CLIToolConfig{Name: "svc", Install: "npm install -g @svc/cli", Docs: "/docs/cli"},
	}))
	wantContains(t, getOK(t, ds, "/llms.txt"), "## CLI", "```sh\nnpm install -g @svc/cli\n```", "[CLI documentation](/docs/cli)")
}

func TestLLMsTxt_AutoLinksAPIAndMCP(t *testing.T) {
	ds := newISOHost(WithAgentReady(AgentReadyConfig{
		Title: "Svc", OpenAPIEndpoint: "/openapi.json", AgentCard: &AgentCardConfig{Name: "Svc", MCPEndpoint: "/mcp"},
	}))
	wantContains(t, getOK(t, ds, "/llms.txt"), "## API", "(/openapi.json)", "## MCP", "(/mcp)")
}

func TestLLMsTxt_AutoLinksSkipHostSectionsThatCoverThem(t *testing.T) {
	ds := newISOHost(WithAgentReady(AgentReadyConfig{
		Title: "Svc", OpenAPIEndpoint: "/openapi.json", AgentCard: &AgentCardConfig{Name: "Svc", MCPEndpoint: "/mcp"},
		Sections: []LLMsTxtSection{{Title: "Docs", Links: []LLMsTxtLink{{Name: "API", URL: "/openapi.json"}, {Name: "MCP", URL: "/mcp"}}}},
	}))
	body := getOK(t, ds, "/llms.txt")
	wantAbsent(t, body, "## API", "## MCP")
	wantEqual(t, strings.Count(body, "/openapi.json"), 1, "openapi.json count")
}

// --- A2A agent card & skills ---

func firstCardIface(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	ifaces, ok := doc["supportedInterfaces"].([]map[string]any)
	if !ok || len(ifaces) != 1 {
		t.Fatalf("supportedInterfaces = %v", doc["supportedInterfaces"])
	}
	return ifaces[0]
}

func TestAgentCard_JSON(t *testing.T) {
	doc := buildAgentCard(&AgentCardConfig{
		Name: "Acme Agent", Description: "does things", Version: "2.0.0",
		URL: "https://acme.example/agent", MCPEndpoint: "/mcp",
	}, "https://acme.example")
	wantMapValues(t, doc, map[string]any{"name": "Acme Agent", "version": "2.0.0"})
	if _, ok := doc["url"]; ok {
		t.Errorf("card must not carry top-level url in v1.0: %v", doc["url"])
	}
	wantMapValues(t, firstCardIface(t, doc), map[string]any{"url": "https://acme.example/mcp", "protocolBinding": "JSONRPC"})
	caps, _ := doc["capabilities"].(map[string]bool)
	if _, ok := caps["pushNotifications"]; !ok {
		t.Errorf("capabilities missing camelCase pushNotifications: %v", caps)
	}
	if _, ok := doc["defaultInputModes"]; !ok {
		t.Errorf("missing camelCase defaultInputModes: %v", doc["defaultInputModes"])
	}
	skills, ok := doc["skills"].([]AgentSkill)
	if !ok || len(skills) != 1 || skills[0].ID != "mcp" {
		t.Errorf("expected single derived mcp skill, got %v", doc["skills"])
	}
}

func TestAgentCard_A2AEndpoint(t *testing.T) {
	doc := buildAgentCard(&AgentCardConfig{
		Name: "Acme Agent", MCPEndpoint: "/mcp", A2AEndpoint: "/a2a",
		Skills: []AgentSkill{{ID: "entity.notes", Name: "Notes records"}},
	}, "https://acme.example")
	wantMapValues(t, firstCardIface(t, doc), map[string]any{
		"url": "https://acme.example/a2a", "protocolBinding": "JSONRPC", "protocolVersion": "1.0",
	})
	caps := doc["capabilities"].(map[string]bool)
	wantEqual(t, caps["streaming"] && caps["pushNotifications"], true, "A2A streaming+push")
}

func TestAgentCard_EmptyA2AEndpointIsByteIdentical(t *testing.T) {
	base := AgentCardConfig{
		Name: "Acme Agent", Description: "does things", Version: "2.0.0",
		URL: "https://acme.example/agent", MCPEndpoint: "/mcp",
	}
	without := buildAgentCard(&base, "https://acme.example")
	base.A2AEndpoint = ""
	a, _ := json.Marshal(without)
	b, _ := json.Marshal(buildAgentCard(&base, "https://acme.example"))
	if !bytes.Equal(a, b) {
		t.Fatalf("empty A2AEndpoint changed card:\n%s\nvs\n%s", a, b)
	}
	wantEqual(t, firstCardIface(t, without)["url"], any("https://acme.example/mcp"), "interface url")
	caps := without["capabilities"].(map[string]bool)
	wantEqual(t, caps["streaming"] || caps["pushNotifications"], false, "MCP capabilities false")
}

func TestAgentCard_A2AEndpointAloneYieldsEmptySkills(t *testing.T) {
	doc := buildAgentCard(&AgentCardConfig{Name: "X", A2AEndpoint: "/a2a"}, "https://acme.example")
	skills, ok := doc["skills"].([]AgentSkill)
	if !ok || len(skills) != 0 {
		t.Fatalf("skills = %v, want []", doc["skills"])
	}
	doc = buildAgentCard(&AgentCardConfig{Name: "X", A2AEndpoint: "/a2a", MCPEndpoint: "/mcp"}, "https://acme.example")
	skills, _ = doc["skills"].([]AgentSkill)
	if len(skills) != 1 || skills[0].ID != "mcp" {
		t.Fatalf("skills = %v, want derived mcp skill", doc["skills"])
	}
}

func TestAgentCard_HTTPServesOnlyTheCardPath(t *testing.T) {
	ds := newAgentReadyHost(WithAgentCard(AgentCardConfig{Name: "X", Description: "d", MCPEndpoint: "/mcp"}))
	rec := get(ds, "/.well-known/agent-card.json")
	wantStatus(t, rec, http.StatusOK)
	wantHeaderContains(t, rec, "Content-Type", "application/json")
	var doc map[string]any
	mustUnmarshalJSON(t, rec.Body.Bytes(), &doc)
	wantEqual(t, doc["name"], any("X"), "card name")
	wantNot200(t, get(ds, "/.well-known/agent.json"), "/.well-known/agent.json")
}

func TestAgentSkillAlwaysEmitsRequiredKeys(t *testing.T) {
	body, err := json.Marshal(AgentSkill{ID: "s1", Name: "Draft"})
	wantNoErr(t, err)
	var m map[string]any
	mustUnmarshalJSON(t, body, &m)
	if _, ok := m["description"]; !ok {
		t.Errorf("SECURITY: [a2a-schema] description key missing from %s", body)
	}
	if tags, ok := m["tags"]; !ok {
		t.Errorf("SECURITY: [a2a-schema] tags key missing from %s", body)
	} else if _, isList := tags.([]any); !isList {
		t.Errorf("tags = %T (%s), want JSON array", tags, body)
	}
	wantAbsent(t, string(body), "null")
}

// --- AI-bot robots.txt ---

func TestRobots_AIBotBlock(t *testing.T) {
	ds := newAgentReadyHost(WithRobots(RobotsConfig{}), WithAgentReady(AgentReadyConfig{AllowAIBots: new(true)}))
	wantContains(t, getOK(t, ds, "/robots.txt"), "User-agent: GPTBot", "User-agent: ClaudeBot", "Allow: /")
}

func TestRobots_AIBotAllow_InheritsHostDisallow(t *testing.T) {
	ds := newAgentReadyHost(
		WithRobots(RobotsConfig{Disallow: []string{"/__gofastr/", "/private"}}),
		WithAgentReady(AgentReadyConfig{AllowAIBots: new(true)}),
	)
	body := getOK(t, ds, "/robots.txt")
	_, after, ok := strings.Cut(body, "User-agent: GPTBot")
	if !ok {
		t.Fatal("GPTBot missing from robots.txt")
	}
	before, _, ok := strings.Cut(after, "Disallow: /__gofastr/")
	if !ok {
		t.Fatalf("GPTBot does not inherit host Disallow:\n%s", body)
	}
	wantAbsent(t, before, "\n\n")
}

func TestRobots_AIBotDeny(t *testing.T) {
	ds := newAgentReadyHost(WithRobots(RobotsConfig{}), WithAgentReady(AgentReadyConfig{AllowAIBots: new(false)}))
	wantContains(t, getOK(t, ds, "/robots.txt"), "User-agent: GPTBot\nDisallow: /")
}

func TestRobots_ContentSignal(t *testing.T) {
	ds := newAgentReadyHost(WithRobots(RobotsConfig{}), WithAgentReady(AgentReadyConfig{ContentSignals: "ai-train=no, search=yes, ai-input=yes"}))
	wantContains(t, getOK(t, ds, "/robots.txt"), "Content-Signal: ai-train=no, search=yes, ai-input=yes")
}

// --- Link headers, markdown negotiation, bundle merge, and base URL ---

func TestWriteAgentLinkHeaders(t *testing.T) {
	ds := newAgentReadyHost(
		WithSitemap(SitemapConfig{BaseURL: "https://ex.com"}),
		WithAgentReady(AgentReadyConfig{
			Title: "T", Summary: "s", OpenAPIEndpoint: "/openapi.json",
			AgentCard: &AgentCardConfig{Name: "N", MCPEndpoint: "/mcp"},
		}),
	)
	req := httptest.NewRequest(http.MethodGet, "/any", nil)
	rec := httptest.NewRecorder()
	ds.writeAgentLinkHeaders(req.Context(), rec, req)
	wantContains(t, rec.Header().Get("Link"),
		`rel="sitemap"`, `rel="llms-txt"`, `rel="agent-card"`, `rel="service"`, `rel="service-desc"`,
		`https://ex.com/sitemap.xml`, `https://ex.com/llms.txt`,
		`https://ex.com/.well-known/agent-card.json`, `https://ex.com/mcp`, `https://ex.com/openapi.json`,
	)
}

func TestAcceptsMarkdown(t *testing.T) {
	for accept, want := range map[string]bool{
		"text/markdown": true, "text/markdown; charset=utf-8": true,
		"text/html, text/markdown, */*": true, "application/json": false, "": false, "text/html": false,
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept", accept)
		wantEqual(t, acceptsMarkdown(req), want, "acceptsMarkdown("+accept+")")
	}
}

func TestMarkdownAlternate(t *testing.T) {
	for in, want := range map[string]string{"/": "/llm.md", "": "/llm.md", "/docs": "/docs/llm.md", "/docs/sub/": "/docs/sub/llm.md"} {
		wantEqual(t, markdownAlternate(in), want, "markdownAlternate("+in+")")
	}
}

func TestMarkdownNegotiation_EndToEnd(t *testing.T) {
	ds := newScreenHost([]*app.Screen{app.NewScreen("/", htmlComp("")).WithTitle("Home")}, WithPublicLLMMD(), WithMarkdownNegotiation())
	for _, tc := range []struct {
		name, want string
		accept     []string
	}{
		{"markdown only", "text/markdown", []string{"text/markdown"}},
		{"markdown variant", "text/markdown", []string{"text/markdown; variant=GFM"}},
		{"markdown charset and variant", "text/markdown", []string{"text/markdown; charset=UTF-8; variant=CommonMark;q=0.8, text/html;q=0.5"}},
		{"lower weight markdown variant", "text/html", []string{"text/markdown; variant=GFM;q=0.1, text/html"}},
		{"HTML preferred", "text/html", []string{"text/html;q=1, text/markdown;q=0.1"}},
		{"markdown preferred", "text/markdown", []string{"text/markdown;q=0.9, text/html;q=0.1"}},
		{"implicit HTML weight", "text/html", []string{"text/markdown;q=0.1, text/html"}},
		{"equal weights", "text/markdown", []string{"text/html, text/markdown"}},
		{"separate header lines", "text/html", []string{"text/markdown;q=0.1", "text/html"}},
		{"wildcard prefers HTML", "text/html", []string{"text/markdown;q=0.1, text/*;q=0.9"}},
		{"exact HTML overrides wildcard", "text/markdown", []string{"text/html;q=0, text/*;charset=utf-8, text/markdown;q=0.1"}},
		{"more specific charset", "text/markdown", []string{`text/html, text/html;charset="utf-8";q=0.2, text/markdown;q=0.5`}},
		{"quoted comma is not a separator", "text/markdown", []string{`application/json;p="a, text/html;q=1, b", text/markdown;q=0.5`}},
		{"invalid markdown weight", "text/html", []string{"text/markdown;q=NaN, text/html"}},
		{"wildcard alone", "text/html", []string{"*/*"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantPrefix(t, getAccept(ds, "/", tc.accept...).Header().Get("Content-Type"), tc.want+";", "Content-Type")
		})
	}
}

func TestMarkdownNegotiation_NoAcceptHeaderIsHTML(t *testing.T) {
	ds := newScreenHost([]*app.Screen{app.NewScreen("/", htmlComp("")).WithTitle("Home")}, WithPublicLLMMD(), WithMarkdownNegotiation())
	wantPrefix(t, get(ds, "/").Header().Get("Content-Type"), "text/html", "Content-Type")
}

func TestNegotiationHonorsAppNoLLMMD(t *testing.T) {
	a := app.NewApp("md-neg-off")
	a.NoLLMMD = true
	a.RegisterScreen(app.NewScreen("/", htmlComp("")).WithTitle("Home"), nil)
	wantPrefix(t, get(New(a, WithPublicLLMMD(), WithMarkdownNegotiation()), "/", "Accept", "text/markdown").Header().Get("Content-Type"), "text/html", "Content-Type")
}

func TestLinkAlternateSkipsNoLLMMD(t *testing.T) {
	link := func(appOff bool, path string) string {
		a := newTestApp("link-off", map[string]component.Component{"/on": htmlComp("on")})
		a.NoLLMMD = appOff
		off := app.NewScreen("/off", htmlComp("off")).WithTitle("Off")
		off.NoLLMMD = true
		a.RegisterScreen(off, nil)
		rec := get(New(a, WithPublicLLMMD(), WithAgentReady(AgentReadyConfig{AgentCard: &AgentCardConfig{Name: "X", MCPEndpoint: "/mcp"}})), path)
		wantStatus(t, rec, http.StatusOK)
		return rec.Header().Get("Link")
	}
	wantContains(t, link(false, "/on"), "/on/llm.md")
	wantAbsent(t, link(false, "/off"), "llm.md")
	wantAbsent(t, link(true, "/on"), "llm.md")
}

func TestWithAgentReady_BundleDefaults(t *testing.T) {
	ds := newAgentReadyHost(WithAgentReady(AgentReadyConfig{Title: "X", Summary: "y"}))
	if ds.agentReady == nil {
		t.Fatal("bundle left agentReady nil")
	}
	wantEqual(t, ds.agentReady.llms != nil, true, "llms")
	wantEqual(t, ds.agentReady.card != nil, true, "card")
	wantEqual(t, ds.agentReady.linkHeaders, true, "linkHeaders")
	wantEqual(t, ds.agentReady.contentNeg, false, "contentNeg")
}

func TestWithAgentReady_ZeroValueIsNoOp(t *testing.T) {
	wantEqual(t, newAgentReadyHost(WithAgentReady(AgentReadyConfig{})).agentReady == nil, true, "agentReady nil")
}

func TestWithAgentReady_MergesGranular(t *testing.T) {
	bundle := WithAgentReady(AgentReadyConfig{Title: "X", Summary: "y"})
	for _, tc := range []struct {
		name string
		opts []Option
	}{
		{"granular before bundle survives", []Option{WithMarkdownNegotiation(), bundle}},
		{"granular after bundle survives", []Option{bundle, WithMarkdownNegotiation()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newAgentReadyHost(tc.opts...)
			if ds.agentReady == nil {
				t.Fatal("agentReady nil")
			}
			wantEqual(t, ds.agentReady.contentNeg && ds.agentReady.llms != nil && ds.agentReady.card != nil, true, "merged fields")
		})
	}
	t.Run("granular card preserved when bundle omits one", func(t *testing.T) {
		ds := newAgentReadyHost(WithAgentCard(AgentCardConfig{Name: "Granular"}), WithAgentReady(AgentReadyConfig{ContentSignals: "search=yes"}))
		if ds.agentReady == nil || ds.agentReady.card == nil {
			t.Fatal("granular card clobbered")
		}
		wantEqual(t, ds.agentReady.card.Name, "Granular", "card.Name")
		wantEqual(t, ds.agentReady.contentSignals, "search=yes", "contentSignals")
	})
}

func TestAgentBundlePreservesUnsetFields(t *testing.T) {
	for _, tc := range []struct {
		name, wantName string
		card           *AgentCardConfig
	}{
		{"derived", "Bundle", nil},
		{"explicit", "Override", &AgentCardConfig{Name: "Override"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := newAgentReadyHost(
				WithLLMsTxt("Original", "keep lede", []LLMsTxtSection{{Title: "Keep section", Links: []LLMsTxtLink{{Name: "Guide", URL: "/guide"}}}}),
				WithAgentCard(AgentCardConfig{Name: "Original", Version: "2.0.0", MCPEndpoint: "/mcp", Streaming: true}),
				WithAgentReady(AgentReadyConfig{Title: "Bundle", AgentCard: tc.card}),
			)
			wantContains(t, getOK(t, host, "/llms.txt"), "# Bundle", "keep lede", "## Keep section", "[Guide](/guide)")
			cardBody := getOK(t, host, "/.well-known/agent-card.json")
			var payload struct {
				Name, Version string
				Capabilities  struct{ Streaming bool }
			}
			mustUnmarshalJSON(t, []byte(cardBody), &payload)
			wantEqual(t, payload.Name, tc.wantName, "card Name")
			wantEqual(t, payload.Version, "2.0.0", "card Version")
			wantEqual(t, payload.Capabilities.Streaming, true, "card Streaming")
			wantContains(t, cardBody, "/mcp")
		})
	}
}

func TestResolveBaseURL(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	ds := newAgentReadyHost(WithAgentReady(AgentReadyConfig{BaseURL: "https://ar.example"}), WithSitemap(SitemapConfig{BaseURL: "https://sm.example"}))
	wantEqual(t, ds.resolveBaseURL(req), "https://ar.example", "agentReady base")
	ds2 := newAgentReadyHost(WithAgentReady(AgentReadyConfig{}), WithSitemap(SitemapConfig{BaseURL: "https://sm.example"}))
	wantEqual(t, ds2.resolveBaseURL(req), "https://sm.example", "sitemap base fallback")
	wantEqual(t, newAgentReadyHost().resolveBaseURL(httptest.NewRequest(http.MethodGet, "https://req.example/x", nil)), "https://req.example", "per-request base")
}

type qrOnlyComp struct{ typ string }

func (c *qrOnlyComp) SetParams(p map[string]string) { c.typ = p["type"] }
func (c *qrOnlyComp) Load(context.Context) error {
	if c.typ != "qr" {
		return app.ErrNotFound
	}
	return nil
}
func (c *qrOnlyComp) Render() render.HTML { return "<p>barcode " + render.HTML(c.typ) + "</p>" }

func TestNotFoundLinkHeaderHasNoMarkdownAlternate(t *testing.T) {
	a := newTestApp("lnf", map[string]component.Component{"/lnf-open": htmlComp("open"), "/lnf-mw": htmlComp("hidden")})
	a.RegisterScreen(app.NewScreen("/lnf-policy", htmlComp("policy")).
		WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return decide.NotFound() })), nil)
	a.Register("/lnf-load/:type", &qrOnlyComp{}, nil)
	ds := New(a, WithPublicLLMMD(), WithAgentReady(AgentReadyConfig{AgentCard: &AgentCardConfig{Name: "X", MCPEndpoint: "/mcp"}}))
	rt := router.New()
	rt.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/lnf-mw") {
				ds.ServeNotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ds.Mount(rt)

	for _, tc := range []struct{ path, wantLink string }{{"/lnf-open", "/lnf-open/llm.md"}, {"/lnf-load/qr", "/lnf-load/qr/llm.md"}} {
		rec := get(rt, tc.path)
		wantStatus(t, rec, http.StatusOK)
		wantHeaderContains(t, rec, "Link", tc.wantLink)
	}
	unmatched := get(rt, "/lnf-nope")
	wantStatus(t, unmatched, http.StatusNotFound)
	wantLink := unmatched.Header().Get("Link")
	if wantLink == "" {
		t.Fatal("unmatched URL missing discovery Link header")
	}
	wantAbsent(t, wantLink, "llm.md")
	for _, path := range []string{"/lnf-mw", "/lnf-policy", "/lnf-load/nope"} {
		rec := get(rt, path)
		wantStatus(t, rec, http.StatusNotFound)
		wantHeader(t, rec, "Link", wantLink)
	}
}

// --- Agent card signing, JWKS, off-curve rejection, and fixture verification ---

func TestSigning_RequiresPinnedBaseURL(t *testing.T) {
	pv := signingMountPanic(WithAgentCard(AgentCardConfig{
		Name: "X", Description: "d", SigningKeys: []AgentCardSigningKey{{KeyID: "k1", Signer: fixedEd25519(t)}},
	}))
	if msg, ok := pv.(string); !ok || !strings.Contains(msg, "requires an explicit BaseURL") {
		t.Fatalf("panic = %v, want BaseURL guidance", pv)
	}
}

func TestSigning_SitemapBaseURLSatisfiesGuard(t *testing.T) {
	if pv := signingMountPanic(
		WithAgentCard(AgentCardConfig{Name: "X", Description: "d", SigningKeys: []AgentCardSigningKey{{KeyID: "k1", Signer: fixedEd25519(t)}}}),
		WithSitemap(SitemapConfig{BaseURL: "https://sm.example"}),
	); pv != nil {
		t.Fatalf("Mount panicked with sitemap base pinned: %v", pv)
	}
}

func TestSigning_RejectsUnsupportedKey(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	wantNoErr(t, err)
	pv := signingMountPanic(signedCardOpt("https://ok.example", AgentCardSigningKey{KeyID: "k1", Signer: rsaKey}))
	if err, ok := pv.(error); !ok || !strings.Contains(err.Error(), "unsupported key type") {
		t.Fatalf("panic = %v, want unsupported key type error", pv)
	}
}

func TestSigning_RejectsNilSignerAndDuplicateKids(t *testing.T) {
	if signingMountPanic(signedCardOpt("https://ok.example", AgentCardSigningKey{KeyID: "k"})) == nil {
		t.Fatal("nil Signer must fail mount")
	}
	edKey := fixedEd25519(t)
	if signingMountPanic(signedCardOpt("https://ok.example", AgentCardSigningKey{KeyID: "same", Signer: edKey}, AgentCardSigningKey{KeyID: "same", Signer: edKey})) == nil {
		t.Fatal("duplicate kid must fail mount")
	}
}

func fetchSignedCard(t *testing.T, srv *httptest.Server, path string) (map[string]any, []any) {
	t.Helper()
	body, resp := getBody(t, srv.URL+path)
	wantEqual(t, resp.StatusCode, http.StatusOK, path+" status")
	var doc map[string]any
	mustUnmarshalJSON(t, []byte(body), &doc)
	sigs, ok := doc["signatures"].([]any)
	if !ok || len(sigs) == 0 {
		t.Fatalf("%s: no signatures: %v", path, doc["signatures"])
	}
	return doc, sigs
}

func digestFor(t *testing.T, alg string, input []byte) []byte {
	t.Helper()
	switch alg {
	case "ES256":
		s := sha256.Sum256(input)
		return s[:]
	case "ES384":
		s := sha512.Sum384(input)
		return s[:]
	case "ES512":
		s := sha512.Sum512(input)
		return s[:]
	}
	t.Fatalf("no digest for alg %q", alg)
	return nil
}

func verifyRawJWS(t *testing.T, pub crypto.PublicKey, alg string, input, sig []byte) bool {
	t.Helper()
	switch p := pub.(type) {
	case ed25519.PublicKey:
		return ed25519.Verify(p, input, sig)
	case *ecdsa.PublicKey:
		size := (p.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*size {
			t.Fatalf("%s signature len = %d, want %d", alg, len(sig), 2*size)
		}
		return ecdsa.Verify(p, digestFor(t, alg, input), new(big.Int).SetBytes(sig[:size]), new(big.Int).SetBytes(sig[size:]))
	default:
		t.Fatalf("unsupported public key %T", pub)
		return false
	}
}

func verifyOneCardSignature(t *testing.T, idx int, raw any, payloadB64 string, pubs map[string]crypto.PublicKey) {
	t.Helper()
	sigObj, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("signature %d not an object", idx)
	}
	protected, _ := sigObj["protected"].(string)
	sigB64, _ := sigObj["signature"].(string)
	if protected == "" || sigB64 == "" {
		t.Fatalf("signature %d missing protected/signature", idx)
	}
	if _, hasHeader := sigObj["header"]; hasHeader {
		t.Errorf("signature %d has unexpected unprotected header", idx)
	}
	var hdr struct {
		Alg, Typ, Kid, Jku string
	}
	mustUnmarshalJSON(t, decodeB64URL(t, protected), &hdr)
	pub, ok := pubs[hdr.Kid]
	if !ok {
		t.Fatalf("signature %d kid %q not in key set", idx, hdr.Kid)
	}
	if !verifyRawJWS(t, pub, hdr.Alg, []byte(protected+"."+payloadB64), decodeB64URL(t, sigB64)) {
		t.Errorf("signature %d (kid %q, alg %s) does NOT verify", idx, hdr.Kid, hdr.Alg)
	}
}

func verifyCardSignatures(t *testing.T, body []byte, pubs map[string]crypto.PublicKey) {
	t.Helper()
	var doc map[string]any
	mustUnmarshalJSON(t, body, &doc)
	sigs, ok := doc["signatures"].([]any)
	if !ok || len(sigs) == 0 {
		t.Fatalf("no signatures: %v", doc["signatures"])
	}
	delete(doc, "signatures")
	payload, err := jcs.Canonicalize(doc)
	wantNoErr(t, err)
	payloadB64 := base64.RawURLEncoding.EncodeToString(payload)
	for i, s := range sigs {
		verifyOneCardSignature(t, i, s, payloadB64, pubs)
	}
}

func parseJWKPublicKey(t *testing.T, k map[string]any) crypto.PublicKey {
	t.Helper()
	switch k["kty"] {
	case "OKP":
		return ed25519.PublicKey(decodeB64URL(t, k["x"].(string)))
	case "EC":
		return &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(decodeB64URL(t, k["x"].(string))),
			Y:     new(big.Int).SetBytes(decodeB64URL(t, k["y"].(string))),
		}
	default:
		t.Fatalf("unexpected JWK kty %v", k["kty"])
		return nil
	}
}

func TestSignedCard_Verifies(t *testing.T) {
	edKey, ecKey := fixedEd25519(t), newECKey(t, elliptic.P256())
	srv, _ := mustSignHost(t, "https://signed.example",
		AgentCardSigningKey{KeyID: "ed-1", Signer: edKey}, AgentCardSigningKey{KeyID: "ec-1", Signer: ecKey})
	body, resp := getBody(t, srv.URL+"/.well-known/agent-card.json")
	wantEqual(t, resp.StatusCode, http.StatusOK, "card status")
	doc, sigs := fetchSignedCard(t, srv, "/.well-known/agent-card.json")
	wantEqual(t, len(sigs), 2, "signature count")
	wantPrefix(t, doc["supportedInterfaces"].([]any)[0].(map[string]any)["url"].(string), "https://signed.example/", "interface url")
	verifyCardSignatures(t, []byte(body), map[string]crypto.PublicKey{"ed-1": edKey.Public(), "ec-1": &ecKey.PublicKey})
}

func TestSignedCard_HostileHostHeader(t *testing.T) {
	edKey := fixedEd25519(t)
	srv, _ := mustSignHost(t, "https://real.example", AgentCardSigningKey{KeyID: "ed-1", Signer: edKey})
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/.well-known/agent-card.json", nil)
	wantNoErr(t, err)
	req.Host = "evil.example"
	resp, err := srv.Client().Do(req)
	wantNoErr(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	raw, err := io.ReadAll(resp.Body)
	wantNoErr(t, err)
	wantAbsent(t, string(raw), "evil.example")
	verifyCardSignatures(t, raw, map[string]crypto.PublicKey{"ed-1": edKey.Public()})
}

func TestJWKS_PublicKeysOnly(t *testing.T) {
	edKey, ecKey := fixedEd25519(t), newECKey(t, elliptic.P256())
	srv, _ := mustSignHost(t, "https://signed.example",
		AgentCardSigningKey{KeyID: "ed-1", Signer: edKey}, AgentCardSigningKey{KeyID: "ec-1", Signer: ecKey})
	body, resp := getBody(t, srv.URL+"/.well-known/jwks.json")
	wantEqual(t, resp.StatusCode, http.StatusOK, "jwks status")
	wantPrefix(t, resp.Header.Get("Content-Type"), "application/jwk-set+json", "jwks Content-Type")
	var set struct{ Keys []map[string]any }
	mustUnmarshalJSON(t, []byte(body), &set)
	wantEqual(t, len(set.Keys), 2, "jwks key count")
	byKid := map[string]map[string]any{}
	for _, k := range set.Keys {
		byKid[k["kid"].(string)] = k
	}
	wantMapValues(t, byKid["ed-1"], map[string]any{
		"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "use": "sig",
		"x": base64.RawURLEncoding.EncodeToString(edKey.Public().(ed25519.PublicKey)),
	})
	wantMapValues(t, byKid["ec-1"], map[string]any{"kty": "EC", "crv": "P-256", "alg": "ES256"})
	wantAbsent(t, body, `"d"`, `"p"`, `"q"`, `"dp"`, `"dq"`, `"qi"`, `"k"`, `"oth"`)
}

func TestKidDefaultsToThumbprint(t *testing.T) {
	ecKey := newECKey(t, elliptic.P256())
	srv, _ := mustSignHost(t, "https://signed.example", AgentCardSigningKey{Signer: ecKey})
	_, sigs := fetchSignedCard(t, srv, "/.well-known/agent-card.json")
	var hdr struct{ Kid string }
	mustUnmarshalJSON(t, decodeB64URL(t, sigs[0].(map[string]any)["protected"].(string)), &hdr)
	xb, yb := make([]byte, 32), make([]byte, 32)
	ecKey.PublicKey.X.FillBytes(xb)
	ecKey.PublicKey.Y.FillBytes(yb)
	sum := sha256.Sum256([]byte(`{"crv":"P-256","kty":"EC","x":"` + base64.RawURLEncoding.EncodeToString(xb) +
		`","y":"` + base64.RawURLEncoding.EncodeToString(yb) + `"}`))
	wantEqual(t, hdr.Kid, base64.RawURLEncoding.EncodeToString(sum[:]), "RFC 7638 thumbprint kid")
}

func TestUnsignedCardUnchanged(t *testing.T) {
	ds := newAgentReadyHost(WithAgentCard(AgentCardConfig{Name: "X", Description: "d"}))
	wantAbsent(t, getOK(t, ds, "/.well-known/agent-card.json"), "signatures")
	wantStatus(t, get(ds, "/.well-known/jwks.json"), http.StatusNotFound)
}

func TestAgentCardAndJWKSSetNoSniffThemselves(t *testing.T) {
	ds := newAgentReadyHost(signedCardOpt("https://signed.example", AgentCardSigningKey{KeyID: "ed-1", Signer: fixedEd25519(t)}))
	r := router.New()
	ds.Mount(r)
	for _, path := range []string{"/.well-known/agent-card.json", "/.well-known/jwks.json"} {
		rec := get(r, path)
		wantStatus(t, rec, http.StatusOK)
		wantHeader(t, rec, "X-Content-Type-Options", "nosniff")
	}
}

func TestSignedCardFixtureVerifies(t *testing.T) {
	dir := filepath.Join("testdata", "signing")
	cardRaw := readJSONFile(t, filepath.Join(dir, "card.json"), nil)
	var jwks struct{ Keys []map[string]any }
	readJSONFile(t, filepath.Join(dir, "jwks.json"), &jwks)
	pubs := map[string]crypto.PublicKey{}
	for _, k := range jwks.Keys {
		pubs[k["kid"].(string)] = parseJWKPublicKey(t, k)
	}
	verifyCardSignatures(t, cardRaw, pubs)
}

func TestSigningFixtureJWKSHasNoPrivateMembers(t *testing.T) {
	var jwks struct{ Keys []map[string]any }
	readJSONFile(t, filepath.Join("testdata", "signing", "jwks.json"), &jwks)
	for _, k := range jwks.Keys {
		for _, priv := range []string{"d", "p", "q", "dp", "dq", "qi", "k"} {
			if _, found := k[priv]; found {
				t.Errorf("committed JWKS key %v carries private member %q", k["kid"], priv)
			}
		}
	}
}

func TestSigning_RejectsOffCurvePoint(t *testing.T) {
	for _, tc := range []struct {
		name  string
		curve elliptic.Curve
	}{
		{"P-256", elliptic.P256()}, {"P-384", elliptic.P384()}, {"P-521", elliptic.P521()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			good := newECKey(t, tc.curve)
			if pv := signingMountPanic(signedCardOpt("https://ok.example", AgentCardSigningKey{KeyID: "bent", Signer: good})); pv != nil {
				t.Fatalf("valid %s key refused at mount: %v", tc.name, pv)
			}
			bad := *good
			bad.PublicKey.Y = new(big.Int).Add(good.PublicKey.Y, big.NewInt(1))
			err, ok := signingMountPanic(signedCardOpt("https://ok.example", AgentCardSigningKey{KeyID: "bent", Signer: &bad})).(error)
			if !ok {
				t.Fatalf("Mount with off-curve %s point did not panic with error", tc.name)
			}
			wantContains(t, err.Error(), "not a valid point", "bent")
		})
	}
}

// --- Origin Vary, content-negotiated 404, and exposure/header security ---

func assertOriginVary(t *testing.T, label string, rec *httptest.ResponseRecorder) {
	t.Helper()
	for _, want := range []string{"Host", "X-Forwarded-Proto"} {
		wantEqual(t, varyHas(rec.Header(), want), true, label+" Vary "+want)
	}
}

func TestAgentCardVaryOnOriginInputs(t *testing.T) {
	ds := newISOHost(WithAgentCard(AgentCardConfig{Name: "t", MCPEndpoint: "/mcp"}), WithTrustedProxies("192.0.2.1"))
	rec := getWithHost(ds, "/.well-known/agent-card.json", "attacker.example", "X-Forwarded-Proto", "https")
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), "https://attacker.example/mcp")
	assertOriginVary(t, "/.well-known/agent-card.json", rec)
}

func TestAgentLinkHeadersVaryOrigin(t *testing.T) {
	ds := newISOHost(WithAgentCard(AgentCardConfig{Name: "t", MCPEndpoint: "/mcp"}), WithAgentLinkHeaders(), WithTrustedProxies("192.0.2.1"))
	rec := getWithHost(ds, "/", "attacker.example", "X-Forwarded-Proto", "https")
	wantStatus(t, rec, http.StatusOK)
	wantHeaderContains(t, rec, "Link", "https://attacker.example/mcp")
	assertOriginVary(t, "page Link headers", rec)
}

func TestNotFound_JSONProblem(t *testing.T) {
	rec := doGet(newISOHost(), "/definitely-not-here", "application/json")
	wantStatus(t, rec, http.StatusNotFound)
	wantHeaderContains(t, rec, "Content-Type", "application/problem+json")
	wantEqual(t, varyHasAccept(rec), true, "Vary: Accept")
	var doc struct {
		Type, Title, Detail string
		Status              int
	}
	mustUnmarshalJSON(t, rec.Body.Bytes(), &doc)
	wantEqual(t, doc.Type, "about:blank", "problem type")
	wantEqual(t, doc.Title, "Not Found", "problem title")
	wantEqual(t, doc.Status, 404, "problem status")
	wantEqual(t, doc.Detail != "", true, "problem detail non-empty")
	wantAbsent(t, rec.Body.String(), "definitely-not-here")
}

func TestNotFound_JSONProblemAcceptVariants(t *testing.T) {
	ds := newISOHost(WithMarkdownNegotiation())
	for _, tc := range []struct {
		name, want string
		accept     []string
	}{
		{"explicit problem JSON", "application/problem+json", []string{"application/problem+json"}},
		{"JSON alias", "application/problem+json", []string{"application/json, text/plain"}},
		{"JSON parameters", "application/problem+json", []string{"application/json; charset=utf-8"}},
		{"higher HTML weight", "text/html", []string{"text/html, application/json;q=0.9"}},
		{"higher problem weight", "application/problem+json", []string{"text/html;q=0.5, application/problem+json;q=0.9"}},
		{"equal weights", "application/problem+json", []string{"text/html, application/json"}},
		{"separate header lines", "application/problem+json", []string{"text/html;q=0.5", "application/json"}},
		{"wildcard prefers HTML", "text/html", []string{"text/*;q=0.9, application/json;q=0.2"}},
		{"exact HTML overrides wildcard", "application/problem+json", []string{"text/html;q=0, */*, application/json;q=0.2"}},
		{"invalid weight", "text/html", []string{"application/problem+json;q=1.5"}},
		{"zero weight", "text/html", []string{"application/problem+json;q=0"}},
		{"explicit refusal overrides alias", "text/html", []string{"application/json, application/problem+json;q=0"}},
		{"explicit weight overrides alias", "text/html", []string{"text/html;q=0.5, application/json, application/problem+json;q=0.2"}},
		{"quoted comma", "text/html", []string{`text/plain;profile="x, application/json, y"`}},
		{"browser default", "text/html", []string{"text/html,application/xhtml+xml,*/*;q=0.8"}},
		{"application wildcard alone", "text/html", []string{"application/*"}},
		{"higher Markdown weight", "text/markdown", []string{"application/json;q=0.2, text/markdown;variant=GFM"}},
		{"equal Markdown and JSON weights", "application/problem+json", []string{"text/markdown, application/json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := getAccept(ds, "/nope", tc.accept...)
			wantStatus(t, rec, http.StatusNotFound)
			ct, _, _ := strings.Cut(rec.Header().Get("Content-Type"), ";")
			wantEqual(t, ct, tc.want, "Content-Type")
			wantEqual(t, varyHasAccept(rec), true, "Vary: Accept")
		})
	}
}

func TestNotFound_MarkdownRecovery(t *testing.T) {
	ds := newISOHost(WithMarkdownNegotiation(), WithSitemap(SitemapConfig{BaseURL: "https://example.com"}), WithLLMsTxt("Test Site", "", nil))
	rec := doGet(ds, "/definitely-not-here", "text/markdown")
	wantStatus(t, rec, http.StatusNotFound)
	wantHeaderContains(t, rec, "Content-Type", "text/markdown")
	wantEqual(t, varyHasAccept(rec), true, "Vary: Accept")
	wantContains(t, rec.Body.String(), "[Home](/)", "[Site map](/sitemap.xml)", "[llms.txt](/llms.txt)")
}

func assert404DiscoveryLink(t *testing.T, host *UIHost, body, path string, wantLinked bool) {
	t.Helper()
	wantEqual(t, strings.Contains(body, "]("+path+")"), wantLinked, "404 links "+path)
	if wantLinked {
		wantStatus(t, doGet(host, path, ""), http.StatusOK)
	}
}

func TestMarkdown404OnlyLinksMounted(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		opts       []Option
	}{
		{name: "neither"},
		{name: "sitemap", want: "/sitemap.xml", opts: []Option{WithSitemap(SitemapConfig{BaseURL: "https://example.com"})}},
		{name: "llms", want: "/llms.txt", opts: []Option{WithLLMsTxt("Test Site", "", nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := newISOHost(append([]Option{WithPublicLLMMD(), WithMarkdownNegotiation()}, tc.opts...)...)
			rec := doGet(host, "/missing", "text/markdown")
			wantStatus(t, rec, http.StatusNotFound)
			for _, p := range []string{"/sitemap.xml", "/llms.txt"} {
				assert404DiscoveryLink(t, host, rec.Body.String(), p, p == tc.want)
			}
		})
	}
}

func TestNotFound_MarkdownNoReflectionGuard(t *testing.T) {
	rec := doGet(newISOHost(WithMarkdownNegotiation()), "/<script>alert(1)</script>", "text/markdown")
	wantStatus(t, rec, http.StatusNotFound)
	wantAbsent(t, rec.Body.String(), "<script>", "alert(1)")
}

func TestNotFound_MarkdownArmRequiresNegotiationOptIn(t *testing.T) {
	wantHeaderContains(t, doGet(newISOHost(), "/nope", "text/markdown"), "Content-Type", "text/html")
}

func TestNotFound_HTMLArmCarriesVary(t *testing.T) {
	rec := doGet(newISOHost(), "/nope", "text/html")
	wantStatus(t, rec, http.StatusNotFound)
	wantEqual(t, varyHasAccept(rec), true, "Vary: Accept")
	wantContains(t, rec.Body.String(), "404")
}

func TestNegotiatedPagesCarryVaryAccept(t *testing.T) {
	ds := newISOHost(WithPublicLLMMD(), WithMarkdownNegotiation())
	md, htmlRec := doGet(ds, "/", "text/markdown"), doGet(ds, "/", "")
	wantHeaderContains(t, md, "Content-Type", "text/markdown")
	wantEqual(t, varyHasAccept(md), true, "markdown Vary: Accept")
	wantHeaderContains(t, htmlRec, "Content-Type", "text/html")
	wantEqual(t, varyHasAccept(htmlRec), true, "HTML Vary: Accept")
}

func TestNonNegotiatedPagesHaveNoVaryAccept(t *testing.T) {
	wantEqual(t, varyHasAccept(doGet(newISOHost(), "/", "")), false, "non-negotiable Vary: Accept")
}

func newDefaultSecHost() *UIHost {
	return newTestHost(map[string]component.Component{"/": htmlComp("home"), "/about": htmlComp("about")})
}

func TestUIHost_PageLLMIndexDisabledByDefault(t *testing.T) {
	wantStatus(t, get(newDefaultSecHost(), "/llm-pages.md"), http.StatusNotFound)
}

func TestUIHost_PageLLMScreenDocDisabledByDefault(t *testing.T) {
	wantStatus(t, get(newDefaultSecHost(), "/about/llm.md"), http.StatusNotFound)
}

func TestUIHost_CreateSessionGETRejected(t *testing.T) {
	wantStatus(t, get(newDefaultSecHost(), "/__gofastr/session"), http.StatusMethodNotAllowed)
}

func TestUIHost_NotFoundCarriesFrameDenyHeader(t *testing.T) {
	wantHeader(t, get(newDefaultSecHost(), "/missing-page"), "X-Frame-Options", "DENY")
}

func TestUIHost_NotFoundCarriesContentSecurityPolicy(t *testing.T) {
	wantEqual(t, get(newDefaultSecHost(), "/missing-page").Header().Get("Content-Security-Policy") != "", true, "CSP")
}

func TestUIHost_NotFoundCarriesNoSniffHeader(t *testing.T) {
	wantHeader(t, get(newDefaultSecHost(), "/missing-page"), "X-Content-Type-Options", "nosniff")
}

func TestUIHost_PageResponsesCarryNoSniffHeader(t *testing.T) {
	wantHeader(t, get(newDefaultSecHost(), "/"), "X-Content-Type-Options", "nosniff")
}

func TestUIHost_PageResponsesCarryReferrerPolicy(t *testing.T) {
	wantEqual(t, get(newDefaultSecHost(), "/").Header().Get("Referrer-Policy") != "", true, "Referrer-Policy")
}

func TestUIHost_RuntimeJSCarriesNoSniffHeader(t *testing.T) {
	wantHeader(t, get(newDefaultSecHost(), "/__gofastr/runtime.js"), "X-Content-Type-Options", "nosniff")
}

func TestUIHost_ColorSchemeJSCarriesNoSniffHeader(t *testing.T) {
	wantHeader(t, get(newDefaultSecHost(), "/__gofastr/color-scheme.js"), "X-Content-Type-Options", "nosniff")
}

func TestUIHost_AppCSSCarriesNoSniffHeader(t *testing.T) {
	wantHeader(t, get(newDefaultSecHost(), "/__gofastr/app.css"), "X-Content-Type-Options", "nosniff")
}

func TestUIHost_ActionsJSCarriesNoSniffHeader(t *testing.T) {
	wantHeader(t, get(newDefaultSecHost(), "/__gofastr/actions.js"), "X-Content-Type-Options", "nosniff")
}

func TestUIHost_WidgetCatalogRequiresAuth(t *testing.T) {
	wantStatus(t, get(newDefaultSecHost(), "/__gofastr/widgets"), http.StatusUnauthorized)
}

func TestUIHost_RuntimeModuleCarriesNoSniffHeader(t *testing.T) {
	wantHeader(t, get(newDefaultSecHost(), "/__gofastr/runtime/widgets.js"), "X-Content-Type-Options", "nosniff")
}

func newAgentLinkHost(opts ...Option) *UIHost {
	base := []Option{WithAgentReady(AgentReadyConfig{AgentCard: &AgentCardConfig{Name: "X", MCPEndpoint: "/mcp"}})}
	return newTestHost(map[string]component.Component{"/": htmlComp("home")}, append(base, opts...)...)
}

func TestDiscoveryURLsIgnoreForwardedProto(t *testing.T) {
	for _, poison := range []string{"https://evil.example/p", "javascript:x"} {
		t.Run(poison, func(t *testing.T) {
			host := newAgentLinkHost(WithTrustedProxies("192.0.2.1"))
			wantAbsent(t, getWithHost(host, "/", "real.example", "X-Forwarded-Proto", poison).Header().Get("Link"), "evil.example", "javascript:")
			wantAbsent(t, getWithHost(host, "/.well-known/agent-card.json", "real.example", "X-Forwarded-Proto", poison).Body.String(), "evil.example", "javascript:")
		})
	}
	wantContains(t, getWithHost(newAgentLinkHost(), "/", "real.example").Header().Get("Link"), "http://real.example/")
	pinned := newAgentLinkHost(WithAgentReady(AgentReadyConfig{BaseURL: "https://pinned.example"}))
	wantAbsent(t, getWithHost(pinned, "/", "real.example", "X-Forwarded-Proto", "https://evil.example/p").Header().Get("Link"), "evil.example", "real.example")
}

func TestLinkAlternatePathControlBytes(t *testing.T) {
	host := newTestHost(map[string]component.Component{"/notes/{slug}": &plainComp{}},
		WithPublicLLMMD(), WithAgentReady(AgentReadyConfig{AgentCard: &AgentCardConfig{Name: "X", MCPEndpoint: "/mcp"}}))

	for _, tc := range []struct{ name, raw string }{{"crlf", "/notes/a%0d%0aX-Injected:%20yes"}, {"nul", "/notes/a%00b"}} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.raw, nil)
			req.Host = "real.example"
			rec := httptest.NewRecorder()
			host.dispatchPage(rec, req)
			wantStatus(t, rec, http.StatusOK)
			link := rec.Header().Get("Link")
			wantContains(t, link, `rel="alternate"`)
			wantEqual(t, textsafe.HasControlBytes(link), false, "Link control bytes")
		})
	}
	injRec := getWithHost(host, "/notes/"+url.PathEscape(`x>, <https://evil.test/mcp>; rel="service", </tail`), "real.example")
	wantStatus(t, injRec, http.StatusOK)
	wantAbsent(t, injRec.Header().Get("Link"), "<https://evil.test")
	wantEqual(t, strings.Count(injRec.Header().Get("Link"), `rel="service"`), 1, `rel="service" count`)
	wantHeaderContains(t, getWithHost(host, "/notes/clean", "real.example"), "Link", "/notes/clean/llm.md")
}
