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
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/browserzone"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/jcs"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/internal/pngtest"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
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

	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	req := httptest.NewRequest(http.MethodGet, "/notes/clean", nil)
	req.Host = "real.example"
	rec := httptest.NewRecorder()
	host.dispatchPage(rec, req.WithContext(i18n.WithPathLocale(req.Context(), set, "es")))
	wantHeaderContains(t, rec, "Link", `<http://real.example/es/notes/clean/llm.md>; rel="alternate"; type="text/markdown"`)
}

func testAppIcons(t *testing.T) map[int][]byte {
	t.Helper()
	out := make(map[int][]byte, len(appIconSizes))
	c := color.NRGBA{R: 30, G: 90, B: 200, A: 255}
	for _, size := range appIconSizes {
		out[size] = pngtest.Solid(t, size, size, c)
	}
	return out
}

func newAppIconHost(t *testing.T, opts ...Option) *UIHost {
	t.Helper()
	a := app.NewApp("x")
	a.Register("/", htmlComp("<div>hi</div>"), nil)
	return New(a, opts...)
}

func newAssetDirHost(t *testing.T) (*UIHost, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "logo.svg"), []byte("<svg>v1</svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := app.NewApp("asset-url-test")
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home"), nil)
	ds := New(a, WithStaticDir(dir))
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)
	return ds, srv, dir
}

type actScreen struct{}

func (s *actScreen) Render() render.HTML {
	return render.HTML(`<div data-component="act"><button>go</button></div>`)
}
func (s *actScreen) Actions() {
	component.On("click", func(ctx *component.ComponentContext) { _ = ctx })
}

func actionsHost() *UIHost {
	a := app.NewApp("t")
	a.Register("/act", &actScreen{}, nil)
	a.Register("/plain", &testHomeComp{}, nil)
	ds := New(a)
	ds.AutoCompileActions()
	return ds
}

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func fetchCacheControl(t *testing.T, rawURL string) string {
	t.Helper()
	resp, err := http.Get(rawURL)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	resp.Body.Close()
	return resp.Header.Get("Cache-Control")
}

func getWithSession(ds *UIHost, target, token string, hdrs ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Add(hdrs[i], hdrs[i+1])
	}
	req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: token})
	req.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: token})
	return serveReq(ds, req)
}

func checkVersionedAsset(t *testing.T, ds *UIHost, path string) {
	t.Helper()
	bare := get(ds, path)
	wantStatus(t, bare, http.StatusOK)
	etag := bare.Header().Get("ETag")
	if etag == "" || bare.Body.Len() == 0 {
		t.Fatalf("bare GET: etag=%q bodyLen=%d, want non-empty", etag, bare.Body.Len())
	}
	wantHeaderContains(t, bare, "Cache-Control", "no-cache")
	wantHeaderContains(t, get(ds, path+"?v="+strings.Trim(etag, `"`)), "Cache-Control", "immutable")
	if cc := get(ds, path+"?v=old-deploy").Header().Get("Cache-Control"); strings.Contains(cc, "immutable") {
		t.Errorf("stale ?v= must not be immutable: %q", cc)
	}
	notMod := get(ds, path, "If-None-Match", etag)
	wantStatus(t, notMod, http.StatusNotModified)
	wantEqual(t, notMod.Body.Len(), 0, "304 body len")
}

func newSessionScriptHost(t *testing.T) *UIHost {
	t.Helper()
	ds := newTestUIHost()
	ds.App.RegisterScreen(app.NewScreen("/session/:id", &paramJSONComp{}).WithTitle("Session"), nil)
	if err := ds.RegisterDocumentScript("/cap.js", func(path string) bool { return strings.HasPrefix(path, "/session/") }); err != nil {
		t.Fatalf("RegisterDocumentScript: %v", err)
	}
	return ds
}

// App icons

func TestWithAppIconsEmitsHeadLinks(t *testing.T) {
	ds := newAppIconHost(t, WithAppIcons(testAppIcons(t)))
	wantContains(t, get(ds, "/").Body.String(),
		`<link rel="icon" type="image/png" sizes="32x32" href="/__gofastr/icons/icon-32.png">`,
		`<link rel="icon" type="image/png" sizes="192x192" href="/__gofastr/icons/icon-192.png">`,
		`<link rel="apple-touch-icon" sizes="180x180" href="/__gofastr/icons/icon-180.png">`,
	)
}

func TestWithAppIconsServesPNGs(t *testing.T) {
	ds := newAppIconHost(t, WithAppIcons(testAppIcons(t)))
	for _, size := range AppIconSizes() {
		u := "/__gofastr/icons/icon-" + strconv.Itoa(size) + ".png"
		w := get(ds, u)
		wantStatus(t, w, http.StatusOK)
		wantHeader(t, w, "Content-Type", "image/png")
		img, err := png.Decode(bytes.NewReader(w.Body.Bytes()))
		if err != nil {
			t.Fatalf("GET %s: not a PNG: %v", u, err)
		}
		if b := img.Bounds(); b.Dx() != size || b.Dy() != size {
			t.Errorf("GET %s: got %dx%d, want %dx%d", u, b.Dx(), b.Dy(), size, size)
		}
	}
}

func TestWithAppIconsServesFaviconICO(t *testing.T) {
	w := get(newAppIconHost(t, WithAppIcons(testAppIcons(t))), "/favicon.ico")
	wantStatus(t, w, http.StatusOK)
	if _, err := png.Decode(bytes.NewReader(w.Body.Bytes())); err != nil {
		t.Errorf("/favicon.ico not a decodable PNG: %v", err)
	}
}

func TestWithAppIconsEmptyOrIncompleteIsSkipped(t *testing.T) {
	for name, icons := range map[string]map[int][]byte{
		"nil": nil, "empty": {}, "incomplete": {32: pngtest.Solid(t, 32, 32, color.NRGBA{A: 255})},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureSlog(t)
			ds := newAppIconHost(t, WithAppIcons(icons))
			wantContains(t, logs.String(), "level=WARN")
			wantAbsent(t, get(ds, "/").Body.String(), "/__gofastr/icons/")
			wantStatus(t, get(ds, "/favicon.ico"), http.StatusNoContent)
		})
	}
	t.Run("complete-no-warning", func(t *testing.T) {
		logs := captureSlog(t)
		_ = newAppIconHost(t, WithAppIcons(testAppIcons(t)))
		wantAbsent(t, logs.String(), "WithAppIcons")
	})
}

func TestWithAppIconsFeedsPWAManifest(t *testing.T) {
	ds := newAppIconHost(t, WithAppIcons(testAppIcons(t)), WithPWA(PWAConfig{}))
	wantContains(t, getOK(t, ds, "/manifest.webmanifest"), "/__gofastr/icons/icon-192.png", "/__gofastr/icons/icon-512.png")
}

func TestWithAppIconsDoesNotOverrideExplicitPWAIcons(t *testing.T) {
	ds := newAppIconHost(t,
		WithPWA(PWAConfig{Icons: []PWAIcon{{Src: "/static/mine-192.png", Sizes: "192x192", Type: "image/png"}}}),
		WithAppIcons(testAppIcons(t)),
	)
	body := get(ds, "/manifest.webmanifest").Body.String()
	wantContains(t, body, "/static/mine-192.png")
	wantAbsent(t, body, "/__gofastr/icons/")
}

// Asset URLs & static versioning

func TestAssetURLAddsContentHash(t *testing.T) {
	ds, _, _ := newAssetDirHost(t)
	got := ds.AssetURL("/logo.svg")
	if !strings.HasPrefix(got, "/logo.svg?v=") || len(got) <= len("/logo.svg?v=") {
		t.Fatalf("AssetURL = %q, want /logo.svg?v=<hash>", got)
	}
	wantEqual(t, ds.AssetURL("/logo.svg"), got, "repeat AssetURL")
}

func TestAssetURLChangesWithContent(t *testing.T) {
	ds, _, dir := newAssetDirHost(t)
	before := ds.AssetURL("/logo.svg")
	p := filepath.Join(dir, "logo.svg")
	if err := os.WriteFile(p, []byte("<svg>v2</svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	if after := ds.AssetURL("/logo.svg"); after == before {
		t.Fatalf("AssetURL kept %q after file changed", after)
	}
}

func TestAssetURLLeavesMissingFile(t *testing.T) {
	ds, _, _ := newAssetDirHost(t)
	for _, p := range []string{"/missing.png", "/", "", "logo.svg", "/../logo.svg", "https://cdn.example/x.js"} {
		wantEqual(t, ds.AssetURL(p), p, "AssetURL("+p+")")
	}
}

func TestVersionedAssetIsImmutable(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	ds, srv, _ := newAssetDirHost(t)
	wantEqual(t, fetchCacheControl(t, srv.URL+ds.AssetURL("/logo.svg")), "public, max-age=31536000, immutable", "Cache-Control")
}

func TestStaleAssetVersionNotImmutable(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	_, srv, _ := newAssetDirHost(t)
	for _, q := range []string{"", "?v=0000", "?v="} {
		wantAbsent(t, fetchCacheControl(t, srv.URL+"/logo.svg"+q), "immutable")
	}
}

func TestVersionedAssetNoStoreInDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	ds, srv, _ := newAssetDirHost(t)
	wantEqual(t, fetchCacheControl(t, srv.URL+ds.AssetURL("/logo.svg")), "no-store", "dev Cache-Control")
}

func TestAssetURLReadsStaticFS(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	ds := newBareHomeHost()
	ds.SetStaticFS(fstest.MapFS{"css/site.css": &fstest.MapFile{Data: []byte("a{}")}})
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)

	u := ds.AssetURL("/css/site.css")
	if !strings.HasPrefix(u, "/css/site.css?v=") {
		t.Fatalf("AssetURL = %q, want versioned URL", u)
	}
	wantEqual(t, fetchCacheControl(t, srv.URL+u), "public, max-age=31536000, immutable", "Cache-Control")
}

func TestReplacedFileNotCertified(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	ds, _, dir := newAssetDirHost(t)
	p := filepath.Join(dir, "logo.svg")
	old, err := atomicfile.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	next := filepath.Join(dir, "logo.svg.new")
	if err := os.WriteFile(next, []byte("<svg>v2, longer</svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.Replace(next, p); err != nil {
		t.Fatal(err)
	}
	newURL := ds.AssetURL("/logo.svg")
	w := httptest.NewRecorder()
	ds.markVersionedStatic(w, httptest.NewRequest(http.MethodGet, newURL, nil), assetKey{rel: "logo.svg"}, old)
	wantHeader(t, w, "Cache-Control", "")

	cur, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer cur.Close()
	w = httptest.NewRecorder()
	ds.markVersionedStatic(w, httptest.NewRequest(http.MethodGet, newURL, nil), assetKey{rel: "logo.svg"}, cur)
	wantHeaderContains(t, w, "Cache-Control", "immutable")
}

// Versioned /__gofastr/* policy, ScriptHandler, If-None-Match, favicon fallback

func TestVersionedAssetPolicy(t *testing.T) {
	ds := newTestUIHost()
	for _, path := range []string{"/__gofastr/app.css", "/__gofastr/runtime.js", "/__gofastr/color-scheme.js"} {
		t.Run(path, func(t *testing.T) { checkVersionedAsset(t, ds, path) })
	}
}

func TestChromeReferencesVersionedAssets(t *testing.T) {
	wantContains(t, get(newBareHomeHost(WithNoInlineFirstPaint()), "/").Body.String(),
		"/__gofastr/app.css?v=", "/__gofastr/runtime.js?v=", "/__gofastr/color-scheme.js?v=")
}

func TestScriptHandlerHeadersAndETag(t *testing.T) {
	js := []byte("window.plug = 1;\n")
	w := get(ScriptHandler(js), "/plug.js")
	wantHeader(t, w, "Content-Type", "application/javascript; charset=utf-8")
	wantHeader(t, w, "X-Content-Type-Options", "nosniff")
	wantHeader(t, w, "ETag", `"`+hashStrings(string(js))+`"`)
	wantEqual(t, w.Body.String(), string(js), "body")
}

func TestScriptHandlerImmutableOnlyWithV(t *testing.T) {
	h := ScriptHandler([]byte("x"))
	wantHeader(t, get(h, "/plug.js?v="+hashStrings("x")), "Cache-Control", "public, max-age=31536000, immutable")
	wantHeader(t, get(h, "/plug.js?v=stale-deploy"), "Cache-Control", "no-cache")
	wantHeader(t, get(h, "/plug.js"), "Cache-Control", "no-cache")
}

func TestScriptHandler304Revalidation(t *testing.T) {
	h := ScriptHandler([]byte("x"))
	w := get(h, "/plug.js", "If-None-Match", get(h, "/plug.js").Header().Get("ETag"))
	wantStatus(t, w, http.StatusNotModified)
	wantEqual(t, w.Body.Len(), 0, "304 body len")
}

func TestScriptURLRoundTripImmutable(t *testing.T) {
	js := []byte("console.log('plug')\n")
	mux := http.NewServeMux()
	mux.Handle("/plug.js", ScriptHandler(js))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	u := ScriptURL("/plug.js", js)
	if !strings.HasPrefix(u, "/plug.js?v=") || ScriptURL("/plug.js", []byte("other")) == u {
		t.Fatalf("bad ScriptURL %q", u)
	}
	resp, err := http.Get(srv.URL + u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	wantEqual(t, resp.Header.Get("Cache-Control"), "public, max-age=31536000, immutable", "Cache-Control")
	body, _ := io.ReadAll(resp.Body)
	wantEqual(t, string(body), string(js), "body")
}

func TestAssetRevalidatesETagList(t *testing.T) {
	h := ScriptHandler([]byte("console.log('x')"))
	etag := get(h, "/x.js").Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	for _, inm := range []string{etag, `"other", ` + etag, "*", "W/" + etag} {
		wantStatus(t, get(h, "/x.js", "If-None-Match", inm), http.StatusNotModified)
	}
	wantStatus(t, get(h, "/x.js", "If-None-Match", `"other"`, "If-None-Match", etag), http.StatusNotModified)
	wantStatus(t, get(h, "/x.js", "If-None-Match", `"other"`), http.StatusOK)
}

func TestWithFaviconServesNoContentWhenFileMissing(t *testing.T) {
	wantStatus(t, get(newBareHomeHost(WithFavicon("/static/favicon.ico")), "/static/favicon.ico"), http.StatusNoContent)
}

func TestWithFaviconDoesNotMaskOtherMissingPaths(t *testing.T) {
	wantStatus(t, get(newBareHomeHost(WithFavicon("/static/favicon.ico")), "/static/something-else.png"), http.StatusNotFound)
}

// Manifest JS & per-screen widget scripts

func TestManifestJSContent(t *testing.T) {
	w := get(actionsHost(), "/__gofastr/manifest.js")
	wantStatus(t, w, http.StatusOK)
	wantContains(t, w.Body.String(),
		"window.__gofastr_catalog=", "window.__gofastr_runtime_modules=",
		"window.__gofastr_behaviors=", "window.__gofastr_actions=", `"act":"`,
	)
	if w.Header().Get("ETag") == "" {
		t.Error("manifest.js carries no ETag")
	}
}

func TestPageExternalizesDataBlocks(t *testing.T) {
	ds := actionsHost()
	page := get(ds, "/act").Body.String()
	wantContains(t, page, "/__gofastr/manifest.js?v=", "/__gofastr/widget/act.js?v=")
	wantAbsent(t, page, `id="gofastr-catalog"`, `id="gofastr-runtime-modules"`, `src="/__gofastr/actions.js"`)
	if strings.Index(page, "/__gofastr/manifest.js") > strings.Index(page, "/__gofastr/runtime.js") {
		t.Error("manifest.js must be injected before runtime.js")
	}
	wantAbsent(t, get(ds, "/plain").Body.String(), "/__gofastr/widget/act.js")
}

func TestWidgetJSGatedAndVersioned(t *testing.T) {
	ds := actionsHost()
	if w := get(ds, "/__gofastr/widget/act.js"); w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
		t.Fatalf("ungated widget JS: status %d, want 401/403", w.Code)
	}
	sess := ds.CreateSession()
	ds.mu.RLock()
	hash := ds.actionHash["act"]
	ds.mu.RUnlock()
	w := getWithSession(ds, "/__gofastr/widget/act.js?v="+hash, sess.Token)
	wantStatus(t, w, http.StatusOK)
	cc := w.Header().Get("Cache-Control")
	if strings.Contains(cc, "immutable") || !strings.Contains(cc, "private") || !strings.Contains(cc, "no-cache") {
		t.Errorf("Cache-Control = %q, want private no-cache without immutable", cc)
	}
	if w.Header().Get("ETag") == "" {
		t.Error("gated asset needs an ETag")
	}
}

func TestPrefetchWithDeadSessionGets204(t *testing.T) {
	ds := actionsHost()
	hdrs := []string{"X-Gofastr-Navigate", "1", "X-Gofastr-From", "/plain", "X-Gofastr-Prefetch", "1"}
	w := get(ds, "/act", hdrs...)
	wantStatus(t, w, http.StatusNoContent)
	wantEqual(t, len(w.Result().Cookies()), 0, "prefetch cookies")
	wantHeader(t, w, "X-Gofastr-Partial", "")

	w2 := getWithSession(ds, "/act", ds.CreateSession().Token, hdrs...)
	wantStatus(t, w2, http.StatusOK)
	wantHeader(t, w2, "X-Gofastr-Partial", "true")
}

// External & document-scoped script rail

func TestRegisterExternalScriptRejectsUnsafe(t *testing.T) {
	ds := newTestUIHost()
	for _, src := range []string{
		"https://evil.com/x.js", "//evil.com/x.js", "javascript:x", "..%2F",
		"/a/../b.js", "/a/./b.js", "/%2e%2e/b.js", `/a\b.js`, "/a%5Cb.js",
		"", "?v=1", "#f", "/x.js#f", "/x\x00.js", "/x\n.js", "/x\r.js", "/x\t.js", "x.js",
	} {
		if err := ds.RegisterExternalScript(src); err == nil {
			t.Errorf("RegisterExternalScript(%q) = nil, want error", src)
		}
	}
}

func TestRegisterExternalScriptAcceptsValid(t *testing.T) {
	ds := newTestUIHost()
	for _, src := range []string{"/x.js", "/x.js?v=abc", "/a/b/c.js", "/x.js?"} {
		if err := ds.RegisterExternalScript(src); err != nil {
			t.Errorf("RegisterExternalScript(%q) = %v, want nil", src, err)
		}
	}
}

func TestRegisterExternalScriptDedupesInOrder(t *testing.T) {
	ds := newTestUIHost()
	for _, src := range []string{"/b.js", "/a.js", "/b.js"} {
		if err := ds.RegisterExternalScript(src); err != nil {
			t.Fatalf("RegisterExternalScript(%q) = %v", src, err)
		}
	}
	page := get(ds, "/").Body.String()
	bTag, aTag := `<script defer src="/b.js"></script>`, `<script defer src="/a.js"></script>`
	wantEqual(t, strings.Count(page, bTag), 1, "/b.js count")
	wantEqual(t, strings.Count(page, aTag), 1, "/a.js count")
	if strings.Index(page, bTag) > strings.Index(page, aTag) {
		t.Error("first-registered /b.js must precede /a.js")
	}
}

func TestRegisterScriptRefusedAfterServing(t *testing.T) {
	ds := newTestUIHost()
	wantStatus(t, get(ds, "/"), http.StatusOK)
	if err := ds.RegisterExternalScript("/x.js"); err == nil || !strings.Contains(err.Error(), "serving") {
		t.Fatalf("RegisterExternalScript after serving = %v, want error mentioning serving", err)
	}
}

func TestExtraScriptEmittedFullPageOnly(t *testing.T) {
	ds := newTestUIHost()
	if err := ds.RegisterExternalScript("/plug.js?v=abc"); err != nil {
		t.Fatal(err)
	}
	tag := `<script defer src="/plug.js?v=abc"></script>`
	page := get(ds, "/").Body.String()
	wantEqual(t, strings.Count(page, tag), 1, "full page tag count")
	if rt, tagAt := strings.Index(page, "/__gofastr/runtime.js"), strings.Index(page, tag); rt == -1 || tagAt == -1 || tagAt < rt {
		t.Errorf("extra script must load after runtime.js (runtime@%d, tag@%d)", rt, tagAt)
	}
	wantAbsent(t, get(ds, "/", "X-Gofastr-Navigate", "1").Body.String(), tag)
}

func TestRegisterScriptKeepsDefaultCSP(t *testing.T) {
	const defaultCSP = "default-src 'self'; img-src 'self' data:; object-src 'none'; worker-src 'self'; " +
		"form-action 'self'; frame-ancestors 'none'; base-uri 'none'; require-trusted-types-for 'script'; trusted-types gofastr"

	getCSP := func(ds *UIHost) string {
		t.Helper()
		csp := get(ds, "/").Header().Get("Content-Security-Policy")
		if csp == "" {
			t.Fatal("missing Content-Security-Policy")
		}
		return csp
	}
	for _, tc := range []struct {
		name  string
		opt   Option
		exact string
	}{{"no-inline", WithNoInlineFirstPaint(), defaultCSP}, {"inline", nil, ""}} {
		makeHost := func() *UIHost {
			ds := newTestUIHost()
			if tc.opt != nil {
				tc.opt(ds)
			}
			return ds
		}
		before := getCSP(makeHost())
		withScript := makeHost()
		if err := withScript.RegisterExternalScript("/plug.js?v=abc"); err != nil {
			t.Fatal(err)
		}
		if after := getCSP(withScript); before != after || (tc.exact != "" && before != tc.exact) {
			t.Errorf("%s: CSP changed: before=%q after=%q", tc.name, before, after)
		}
	}
}

func TestDocumentScriptScopedEmission(t *testing.T) {
	ds := newSessionScriptHost(t)
	tag := `<script defer src="/cap.js" data-cui-doc></script>`
	for _, p := range []string{"/session/42", "/session/7"} {
		wantEqual(t, strings.Count(getOK(t, ds, p), tag), 1, p+" doc script count")
	}
	wantAbsent(t, getOK(t, ds, "/"), `src="/cap.js"`)
}

func TestDocumentScriptInRouteManifest(t *testing.T) {
	ds := newSessionScriptHost(t)
	var session, home map[string]any
	for _, e := range manifestEntries(t, ds) {
		if e["path"] == "/session/:id" {
			session = e
		} else if e["path"] == "/" {
			home = e
		}
	}
	if session == nil || home == nil {
		t.Fatalf("manifest missing routes: %v", manifestEntries(t, ds))
	}
	if !reflect.DeepEqual(session["docScripts"], []any{"/cap.js"}) {
		t.Errorf("/session/:id docScripts = %v, want [/cap.js]", session["docScripts"])
	}
	if _, ok := home["docScripts"]; ok {
		t.Errorf("out-of-scope / carries docScripts: %v", home["docScripts"])
	}
}

func TestDocumentScriptManifestSorted(t *testing.T) {
	ds := newTestUIHost()
	for _, src := range []string{"/b.js", "/a.js"} {
		if err := ds.RegisterDocumentScript(src, func(string) bool { return true }); err != nil {
			t.Fatal(err)
		}
	}
	if err := ds.RegisterExternalScript("/plain.js"); err != nil {
		t.Fatal(err)
	}
	for _, e := range manifestEntries(t, ds) {
		if e["path"] == "/" {
			if !reflect.DeepEqual(e["docScripts"], []any{"/a.js", "/b.js"}) {
				t.Errorf("docScripts = %v, want [/a.js /b.js]", e["docScripts"])
			}
			return
		}
	}
	t.Fatal("manifest has no / entry")
}

func TestDocumentScriptRegistrationRefusals(t *testing.T) {
	always := func(string) bool { return true }
	if err := newTestUIHost().RegisterDocumentScript("/cap.js", nil); err == nil {
		t.Error("nil scope = nil error")
	}
	ds := newTestUIHost()
	if err := ds.RegisterExternalScript("/cap.js"); err != nil {
		t.Fatal(err)
	}
	if err := ds.RegisterDocumentScript("/cap.js", always); err == nil {
		t.Error("document registration of every-page src = nil")
	}
	ds2 := newTestUIHost()
	if err := ds2.RegisterDocumentScript("/cap.js", always); err != nil {
		t.Fatal(err)
	}
	if err := ds2.RegisterDocumentScript("/cap.js", func(string) bool { return false }); err == nil {
		t.Error("second scope on one src = nil")
	}
	ds3 := newTestUIHost()
	_ = get(ds3, "/")
	if err := ds3.RegisterDocumentScript("/cap.js", always); err == nil {
		t.Error("registration after serving = nil")
	}
}

func TestDocumentScriptScopeSeesRoutePattern(t *testing.T) {
	ds := newTestUIHost()
	ds.App.RegisterScreen(app.NewScreen("/session/:id", &paramJSONComp{}).WithTitle("Session"), nil)
	if err := ds.RegisterDocumentScript("/pat.js", func(path string) bool { return path == "/session/:id" }); err != nil {
		t.Fatal(err)
	}
	if err := ds.RegisterDocumentScript("/concrete.js", func(path string) bool { return path == "/session/42" }); err != nil {
		t.Fatal(err)
	}
	body := get(ds, "/session/42").Body.String()
	wantContains(t, body, `<script defer src="/pat.js" data-cui-doc></script>`)
	wantAbsent(t, body, `src="/concrete.js"`)
	manifest := ds.buildRouteScriptUncached(context.Background())
	wantContains(t, manifest, `"docScripts":["/pat.js"]`)
	wantAbsent(t, manifest, "/concrete.js")
}

func TestWithExtraScriptsHoldsTheRailGrammar(t *testing.T) {
	bad := []string{
		"https://cdn.evil.example/x.js", "//evil.example/x.js", `/\evil.example/x.js`,
		"javascript:alert(1)", "relative.js", "/a/../x.js", "/x.js#frag",
	}
	for _, src := range bad {
		if err := New(app.NewApp("probe")).RegisterExternalScript(src); err == nil {
			t.Fatalf("setup: RegisterExternalScript accepted %q", src)
		}
	}
	page := get(newBareHomeHost(WithExtraScripts(append(bad, "/good.js?v=1", "/good.js?v=1")...)), "/").Body.String()
	for _, src := range bad {
		wantAbsent(t, page, `src="`+src+`"`, "evil.example")
	}
	wantEqual(t, strings.Count(page, `src="/good.js?v=1"`), 1, "good src count")
	if i, j := strings.Index(page, `src="/good.js?v=1"`), strings.Index(page, "</head>"); i < 0 || i > j {
		t.Errorf("good src at %d, </head> at %d: rail must close <head>", i, j)
	}
}

func TestDocumentScriptScopeReentersHost(t *testing.T) {
	host := newTestUIHost()
	if err := host.RegisterDocumentScript("/doc.js", func(string) bool {
		return host.RegisterExternalScript("/nested.js") == nil
	}); err != nil {
		t.Fatal(err)
	}
	result := make(chan []string, 1)
	go func() { result <- host.ExtraScriptSrcs([]string{"/"}) }()
	select {
	case got := <-result:
		if !slices.Equal(got, []string{"/doc.js"}) {
			t.Fatalf("first snapshot = %v, want [/doc.js]", got)
		}
	case <-time.After(time.Second):
		t.Fatal("ExtraScriptSrcs blocked while scope registered another script")
	}
	if got := host.ExtraScriptSrcs([]string{"/"}); !slices.Equal(got, []string{"/doc.js", "/nested.js"}) {
		t.Fatalf("next snapshot = %v, want [/doc.js /nested.js]", got)
	}
}

// zonePage shows a noon in the browser's zone, or in New York until it is known.
type zonePage struct {
	component.ContextOnly
	drawn  *atomic.Int32
	always string
	link   string
}

func (p *zonePage) RenderCtx(ctx context.Context) render.HTML {
	p.drawn.Add(1)
	z := browserzone.From(ctx)
	if z == nil || p.always != "" {
		z, _ = time.LoadLocation("America/New_York")
	}
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC).In(z).Format("15:04")
	return render.Join(render.Tag("p", map[string]string{"id": "at"}, render.Text(at)),
		render.Tag("a", map[string]string{"id": "next", "href": p.link}, render.Text("Next")), browserzone.Detect(z))
}

// A first visit from Berlin ends on Berlin times, drawn again once; a page that keeps its own zone
// is not drawn in a loop.
func TestBrowserZoneRedrawsThePageOnce(t *testing.T) {
	for _, c := range []struct{ name, always, want string }{{"follows", "", "13:00"}, {"keeps its own", "yes", "07:00"}} {
		t.Run(c.name, func(t *testing.T) {
			drawn := &atomic.Int32{}
			site := app.NewApp("zone")
			site.RegisterScreen(app.NewScreen("/", &zonePage{drawn: drawn, always: c.always}).WithTitle("Zone"), nil)
			mux := http.NewServeMux()
			ds := New(site)
			mux.Handle("/", ds)
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			ctx := chromedptest.Context(t)
			before := drawn.Load()
			var at, focused string
			if err := chromedp.Do(ctx, chromedptest.Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: "Europe/Berlin"}), chromedp.Navigate(srv.URL+"/"),
				chromedp.Poll[chromedp.Void](`document.cookie.includes('gofastr_tz=Europe%2FBerlin') && document.getElementById('at')?.textContent === '`+c.want+`'`),
				chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`document.getElementById('at').textContent`, &at),
				chromedptest.EvalInto(`document.activeElement.tagName`, &focused)); err != nil {
				t.Fatal(err)
			}
			if at != c.want || drawn.Load()-before != 2 {
				t.Errorf("the page reads %q after %d draws, want %q after 2", at, drawn.Load()-before, c.want)
			}
			if focused != "BODY" {
				t.Errorf("the redraw moved focus to %s, which draws a ring round the page", focused)
			}
		})
	}
}

// A browser that changes zone before a client navigation ends on a page drawn in the new one.
func TestBrowserZoneRedrawsAPageItNavigatesTo(t *testing.T) {
	site := app.NewApp("zone")
	for _, path := range []string{"/", "/next"} {
		site.RegisterScreen(app.NewScreen(path, &zonePage{drawn: &atomic.Int32{}, link: "/next"}).WithTitle("Zone "+path), nil)
	}
	mux := http.NewServeMux()
	mux.Handle("/", New(site))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	zone := func(id string) chromedp.Action[chromedp.Void] {
		return chromedptest.Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: id})
	}
	reads := func(path, at string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](`location.pathname === '`+path+`' && document.getElementById('at')?.textContent === '`+at+`'`, chromedp.WithPollingTimeout(5*time.Second))
	}
	if err := chromedp.Do(chromedptest.Context(t), zone("Europe/Berlin"), chromedp.Navigate(srv.URL+"/"), reads("/", "13:00"),
		zone("America/New_York"), chromedp.Evaluate[chromedp.Void](`document.getElementById('next').click()`), reads("/next", "07:00")); err != nil {
		t.Fatal(err)
	}
}

// choicePage writes a noon and offers the reader both time choices.
type choicePage struct {
	component.ContextOnly
	def browserzone.Display
}

func (p choicePage) RenderCtx(ctx context.Context) render.HTML {
	ctx = browserzone.With(ctx, p.def)
	at := i18n.Time(ctx, browserzone.In(ctx, time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)), i18n.TimeShort)
	pick := func(id string, attrs map[string]string, values ...string) render.HTML {
		var opts []render.HTML
		for _, v := range values {
			opts = append(opts, render.Tag("option", map[string]string{"value": v}, render.Text(v)))
		}
		attrs["id"], attrs["aria-label"] = id, id
		return render.Tag("select", attrs, opts...)
	}
	return render.Join(render.Tag("p", map[string]string{"id": "at"}, render.Text(at)),
		pick("zone", browserzone.ZoneChoice(), "", "browser", "UTC", "Asia/Tokyo"),
		render.Tag("div", browserzone.HoursChoice(), pick("hours", map[string]string{}, "auto", "24")),
		render.Tag("button", map[string]string{"id": "other", "type": "button", "tabindex": "-1"}, render.Text("Other")),
		render.Tag("form", nil, render.VoidTag("input", map[string]string{"id": "name", "aria-label": "Name", "value": "Ada"})),
		render.HTML(strings.Repeat("<p>A line of the page.</p>", 60)),
		render.Tag("p", map[string]string{"id": "end"}, render.Text("The end.")),
		browserzone.Follow(ctx))
}

// choiceSite serves choicePage at / and /report to a browser in Berlin. A page asked for with the
// 24-hour clock and no zone chosen takes a while, and /broken takes a while to fail.
func choiceSite(t *testing.T, def browserzone.Display) (context.Context, string) {
	t.Helper()
	site := app.NewApp("choice")
	site.RegisterScreen(app.NewScreen("/", choicePage{def: def}).WithTitle("Choice"), nil)
	site.RegisterScreen(app.NewScreen("/report", choicePage{def: def}).WithTitle("Report"), nil)
	h := New(site)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c := r.Header.Get("Cookie"); r.URL.Path == "/" && strings.Contains(c, "gofastr_hours=24") && !strings.Contains(c, "gofastr_zone=") {
			time.Sleep(600 * time.Millisecond)
		}
		if r.URL.Path == "/broken" {
			time.Sleep(600 * time.Millisecond)
			http.Error(w, "no", http.StatusServiceUnavailable)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	// Without focus emulation a headless page fires no focus events.
	if err := chromedp.Do(ctx, chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}),
		chromedptest.Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: "Europe/Berlin"}),
		chromedp.Navigate(srv.URL+"/")); err != nil {
		t.Fatal(err)
	}
	return ctx, srv.URL
}

func until(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(5*time.Second))
}

func reads(at string) chromedp.Action[chromedp.Void] {
	return until(`document.getElementById('at')?.textContent.replace('\u202f', ' ') === '` + at + `'`)
}

func holdsFocus(id string) chromedp.Action[chromedp.Void] {
	return until(`document.activeElement?.id === '` + id + `'`)
}

func run(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](`(() => {` + js + `})()`)
}

func pick(id, value string) chromedp.Action[chromedp.Void] {
	return run(`const el = document.getElementById('` + id + `'); el.focus(); el.value = '` + value + `'; el.dispatchEvent(new Event('change', {bubbles: true}));`)
}

// Picking a zone or a clock redraws the page with it, a full load keeps it, and going back to the
// browser's zone follows the browser again.
func TestTimeChoiceRedrawsAndSticks(t *testing.T) {
	ctx, url := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"),
		pick("hours", "24"), reads("13:00"), holdsFocus("hours"),
		pick("zone", "Asia/Tokyo"), reads("21:00"), holdsFocus("zone"),
		chromedp.Navigate(url+"/"), reads("21:00"),
		pick("zone", "browser"), reads("13:00")); err != nil {
		t.Fatal(err)
	}
}

// A second choice made while the page is still being redrawn for the first one shows both.
func TestSecondTimeChoiceIsNotLost(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), pick("hours", "24"), pick("zone", "Asia/Tokyo"), reads("21:00"), holdsFocus("zone")); err != nil {
		t.Fatal(err)
	}
}

// A page kept for a return visit is drawn again after a choice.
func TestTimeChoiceReachesKeptPages(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"),
		run(`__gofastr.navigate('/report')`), until(`document.title.startsWith('Report')`), reads("1:00 PM"),
		run(`__gofastr.navigate('/')`), until(`document.title.startsWith('Choice')`), reads("1:00 PM"),
		pick("hours", "24"), reads("13:00"),
		run(`__gofastr.navigate('/report')`), until(`document.title.startsWith('Report')`), reads("13:00")); err != nil {
		t.Fatal(err)
	}
}

// A reader who has moved on keeps the control they went to, and the first switch to the browser's
// zone draws the page once.
func TestTimeChoiceFocus(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), pick("hours", "24"), run(`document.getElementById('other').focus()`),
		reads("13:00"), holdsFocus("other"),
		// The router puts the focus in the fresh page, away from what it did not replace too.
		run(`const b = document.createElement('button'); b.id = 'bar'; b.append('Bar'); document.body.prepend(b);
			const el = document.getElementById('hours'); el.value = 'auto'; el.dispatchEvent(new Event('change', {bubbles: true})); b.focus();`),
		reads("1:00 PM"), holdsFocus("bar")); err != nil {
		t.Errorf("after moving on: %v", err)
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	ctx, _ = choiceSite(t, browserzone.Display{Zone: tokyo})
	if err := chromedp.Do(ctx, reads("9:00 PM"), run(`window.draws = 0; addEventListener('gofastr:navigate', () => window.draws++)`),
		pick("zone", "browser"), reads("1:00 PM"), chromedp.Sleep(400*time.Millisecond), holdsFocus("zone"), until(`window.draws === 1`)); err != nil {
		t.Errorf("first switch to the browser's zone: %v", err)
	}
}

// typeName edits the form's field, telling the page about it with the event named.
func typeName(event, v string) chromedp.Action[chromedp.Void] {
	return run(`const el = document.getElementById('name'); el.value = '` + v + `'; el.dispatchEvent(new Event('` + event + `', {bubbles: true}));`)
}

// A choice does not draw over a form with edits, one that puts back what the page came with too. The
// next page shows it, and so does this one once the edits are saved.
func TestTimeChoiceKeepsEdits(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	kept := func(name, at string) chromedp.Action[chromedp.Void] {
		return until(`document.getElementById('name').value === '` + name + `' && document.getElementById('at').textContent.replace('\u202f', ' ') === '` + at + `'`)
	}
	wait := chromedp.Sleep(900 * time.Millisecond)
	if err := chromedp.Do(ctx, reads("1:00 PM"), typeName("input", "Grace"), pick("hours", "24"), wait, kept("Grace", "1:00 PM"),
		// A reset another listener stops leaves the edits.
		run(`const f = document.querySelector('form'); f.addEventListener('reset', (e) => e.preventDefault(), {once: true}); f.reset();`),
		pick("zone", "UTC"), wait, kept("Grace", "1:00 PM"),
		run(`document.querySelector('form').dispatchEvent(new CustomEvent('gofastr:formresult', {bubbles: true, detail: {ok: true}}))`),
		pick("zone", "Asia/Tokyo"), reads("21:00"),
		typeName("change", "Ada"), pick("zone", "UTC"), wait, kept("Ada", "21:00"),
		run(`__gofastr.navigate('/report')`), until(`document.title.startsWith('Report')`), reads("12:00")); err != nil {
		t.Fatal(err)
	}
}

// A choice made while Back is still loading shows on that page, which stays where it was scrolled to,
// whatever was typed on the page left.
func TestTimeChoiceDuringBack(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), pick("hours", "24"), reads("13:00"),
		run(`location.hash = 'at'; scrollTo(0, 500)`), until(`scrollY === 500`), chromedp.Sleep(200*time.Millisecond),
		run(`__gofastr.navigate('/report')`), until(`document.title.startsWith('Report') && scrollY === 0`), typeName("input", "Grace"),
		run(`__gofastr.invalidate('*'); history.back()`), until(`location.pathname === '/' && document.title.startsWith('Report')`),
		pick("zone", "Asia/Tokyo"), until(`document.title.startsWith('Choice')`), reads("21:00"), chromedp.Sleep(200*time.Millisecond),
		until(`scrollY === 500`)); err != nil {
		t.Fatal(err)
	}
}

// A jump to a #fragment made while the page is being redrawn stays where it went.
func TestTimeChoiceDuringAJump(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), run(`location.hash = 'at'`), pick("hours", "24"),
		run(`document.getElementById('end').scrollIntoView(); location.hash = 'end'; window.jumped = scrollY`), until(`window.jumped > 100`),
		reads("13:00"), chromedp.Sleep(200*time.Millisecond), until(`scrollY === window.jumped`),
		// Any other refresh, and a page opened meanwhile, scroll to their fragment as before.
		run(`scrollTo(0, 0); __gofastr.refresh()`), until(`scrollY === window.jumped`),
		run(`scrollTo(0, 0)`), pick("hours", "24"), run(`__gofastr.navigate('/report#end')`),
		until(`document.title.startsWith('Report')`), chromedp.Sleep(200*time.Millisecond), until(`scrollY === window.jumped`)); err != nil {
		t.Fatal(err)
	}
}

// A choice made while a page that fails is loading shows on the page that stays.
func TestTimeChoiceDuringAFailedLoad(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), run(`__gofastr.navigate('/broken')`), pick("hours", "24"), reads("13:00")); err != nil {
		t.Fatal(err)
	}
}

// A redraw that fails leaves the next refresh of the page alone: it scrolls to its fragment and does
// not send the focus back to the choice.
func TestTimeChoiceAfterAFailedRedraw(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"),
		run(`window.online = window.fetch; window.fetch = () => Promise.reject(new TypeError('down'))`),
		pick("hours", "24"), until(`!!document.querySelector('.cui-nav-toast') && !document.documentElement.hasAttribute('aria-busy')`), reads("1:00 PM"),
		run(`window.fetch = window.online; document.activeElement.blur(); location.hash = 'end'; window.jumped = scrollY;`), until(`window.jumped > 100`),
		run(`scrollTo(0, 0); __gofastr.refresh()`),
		reads("13:00"), until(`scrollY === window.jumped`), chromedp.Sleep(200*time.Millisecond),
		until(`scrollY === window.jumped && document.activeElement?.id !== 'hours'`)); err != nil {
		t.Fatal(err)
	}
}

// keepsForm fails when a choice made after edit draws the page again.
func keepsForm(t *testing.T, ctx context.Context, name string, edit chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, reads("1:00 PM"), edit, run(`const was = __gofastr.refresh; __gofastr.refresh = () => { window.redrew = true; was(); }`),
		pick("hours", "24"), chromedp.Sleep(900*time.Millisecond), reads("1:00 PM"), until(`!window.redrew`)); err != nil {
		t.Errorf("%s: %v", name, err)
	}
}

// The edits a choice keeps include those in a field outside <main> whose form is inside it, those in
// another area the router fills, and those the leave guard knows of. A form in the lasting layout is not
// drawn over, so it holds nothing up.
func TestTimeChoiceKeepsEditsElsewhere(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	keepsForm(t, ctx, "field in the header", run(`document.querySelector('main form').id = 'f';
		const el = document.createElement('input'); el.setAttribute('form', 'f'); document.body.prepend(el);
		el.value = 'Grace'; el.dispatchEvent(new Event('input', {bubbles: true}));`))
	ctx, _ = choiceSite(t, browserzone.Display{})
	form := func(area string) chromedp.Action[chromedp.Void] {
		return run(`const [el, f, c] = ['div', 'form', 'input'].map((n) => document.createElement(n));
			el.setAttribute('` + area + `', 'side'); f.append(c); el.append(f); document.body.prepend(el);
			c.value = 'Grace'; c.dispatchEvent(new Event('input', {bubbles: true}));`)
	}
	for _, area := range []string{"data-cui-outlet", "data-cui-area", "data-cui-layout-slot"} {
		ctx, _ = choiceSite(t, browserzone.Display{})
		keepsForm(t, ctx, area, form(area))
	}
	ctx, _ = choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), form("data-lasting"), pick("hours", "24"), reads("13:00")); err != nil {
		t.Errorf("form in the lasting layout: %v", err)
	}
	ctx, _ = choiceSite(t, browserzone.Display{})
	keepsForm(t, ctx, "leave guard", run(`__gofastr._leaveGuard = {dirtyIn: () => document.body}`))
}

// What was typed or picked before the behaviour arrived is an edit too, and what the page came with is not.
func TestTimeChoiceKeepsEarlyEdits(t *testing.T) {
	const fields = `<form><input id="text" value="Ada"><input id="tick" type="checkbox"><textarea id="area">x</textarea>
		<input type="color" id="color"><input type="color" id="color2" value="#ABCDEF">
		<input type="range" id="range"><input type="range" id="range2" min="3" max="9" value="1"><input type="hidden" id="hid" value="1">
		<select id="one"><option disabled>-</option><option>a</option><option>b</option></select>
		<select id="set"><option>a</option><option selected>b</option></select>
		<select id="many" multiple><option selected>a</option><option>b</option><option selected>c</option></select>
		<select id="list" size="2"><option>a</option><option>b</option></select>
		<select id="group"><optgroup disabled><option>a</option></optgroup><option>b</option><option>c</option></select>
		<input name="reset" id="clash"></form>
		<input id="away" form="named" value="Ada"><form id="named"></form>`
	for _, c := range []struct {
		name, edit string
		kept       bool
	}{
		{"nothing", ``, false}, {"hidden", `$('hid').value = '2'`, false},
		{"text", `$('text').value = 'Grace'`, true}, {"tick", `$('tick').checked = true`, true}, {"area", `$('area').value = 'y'`, true},
		{"color", `$('color').value = '#112233'`, true}, {"color with a default", `$('color2').value = '#112233'`, true},
		{"range", `$('range').value = '7'`, true}, {"range with a default", `$('range2').value = '7'`, true},
		{"one", `$('one').value = 'b'`, true}, {"set", `$('set').value = 'a'`, true}, {"many", `$('many').options[1].selected = true`, true},
		{"list", `$('list').value = 'a'`, true}, {"group", `$('group').value = 'c'`, true}, {"away", `$('away').value = 'Grace'`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := earlyEdit(t, fields, c.edit)
			want := "13:00"
			if c.kept {
				want = "1:00 PM"
			}
			if err := chromedp.Do(ctx, until(`!!__gofastr.loadedModules.browserzone`), pick("hours", "24"),
				chromedp.Sleep(700*time.Millisecond), reads(want)); err != nil {
				t.Errorf("want the page at %s: %v", want, err)
			}
		})
	}
}

// earlyEdit opens a page with fields that makes the edit, then says so, and only then gets the behaviour.
func earlyEdit(t *testing.T, fields, edit string) context.Context {
	t.Helper()
	edited := make(chan struct{})
	site := app.NewApp("early")
	site.RegisterScreen(app.NewScreen("/", earlyPage{fields: fields}).WithTitle("Early"), nil)
	h := New(site)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/edited" {
			close(edited)
			return
		}
		if strings.Contains(r.URL.Path, "browserzone") {
			select {
			case <-edited:
			case <-r.Context().Done():
			}
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx, chromedptest.Send(page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
		Source: `document.addEventListener('DOMContentLoaded', () => { const $ = (id) => document.getElementById(id); ` + edit + `; fetch('/edited'); })`,
	}), chromedp.Navigate(srv.URL+"/")); err != nil {
		t.Fatal(err)
	}
	return ctx
}

type earlyPage struct {
	component.ContextOnly
	fields string
}

func (p earlyPage) RenderCtx(ctx context.Context) render.HTML {
	return render.Join(choicePage{def: browserzone.Display{Zone: time.FixedZone("CET", 3600)}}.RenderCtx(ctx), render.HTML(p.fields))
}

// A page opened without a time learns the browser's zone when a poll brings the first one.
func TestPolledTimeLearnsTheZone(t *testing.T) {
	site := app.NewApp("polled")
	site.RegisterScreen(app.NewScreen("/", polledPage{}).WithTitle("Polled"), nil)
	h := New(site)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rows" {
			h.ServeHTTP(w, r)
			return
		}
		ctx := browserzone.With(app.WithRequest(r.Context(), r), browserzone.Display{Hours: i18n.Hour24})
		at := i18n.Time(ctx, browserzone.In(ctx, time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)), i18n.TimeShort)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(render.Join(render.Tag("p", map[string]string{"id": "at"}, render.Text(at)), browserzone.Follow(ctx))))
	}))
	t.Cleanup(srv.Close)
	if err := chromedp.Do(chromedptest.Context(t), chromedptest.Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: "Europe/Berlin"}),
		chromedp.Navigate(srv.URL+"/"),
		// Polls run five seconds apart at the least.
		chromedp.Poll[chromedp.Void](`document.getElementById('at')?.textContent === '13:00'`, chromedp.WithPollingTimeout(20*time.Second))); err != nil {
		t.Fatal(err)
	}
}

type polledPage struct{}

func (polledPage) Render() render.HTML {
	return render.Tag("div", map[string]string{"data-cui-poll": "5s", "data-cui-poll-src": "/rows"}, render.Text("Nothing yet."))
}

func TestARDDiscoveryLinksAndAgentmap(t *testing.T) {
	ds := newISOHost(
		WithSitemap(SitemapConfig{BaseURL: "https://acme.example"}),
		WithRobots(RobotsConfig{Disallow: []string{"/__gofastr/"}}),
		WithAgentReady(AgentReadyConfig{Title: "Acme", Summary: "Acme app"}),
	)
	ds.SetARDManifestPaths("/.well-known/ai-catalog.json", "/.well-known/ard.json")
	ds.SetRSLPath("/license.xml")

	rec := get(ds, "/")
	wantStatus(t, rec, http.StatusOK)
	linkHdr := rec.Header().Get("Link")
	wantContains(t, linkHdr,
		`<https://acme.example/.well-known/ai-catalog.json>; rel="ai-catalog"; type="application/ai-catalog+json"`,
		`<https://acme.example/.well-known/ard.json>; rel="ard"; type="application/ai-catalog+json"`,
		`<https://acme.example/license.xml>; rel="license"; type="application/rsl+xml"`,
	)
	body := rec.Body.String()
	wantContains(t, body,
		`<link rel="ai-catalog" type="application/ai-catalog+json" href="/.well-known/ai-catalog.json">`,
		`<link rel="ard" type="application/ai-catalog+json" href="/.well-known/ard.json">`,
		`<link rel="license" type="application/rsl+xml" href="/license.xml">`,
	)

	robots, ok := ds.RobotsTXT("")
	if !ok {
		t.Fatal("RobotsTXT returned false")
	}
	wantContains(t, robots,
		"Agentmap: https://acme.example/.well-known/ai-catalog.json\n",
		"License: https://acme.example/license.xml\n",
	)

	explicit := newISOHost(WithRobots(RobotsConfig{
		AgentmapURL: "https://cdn.acme.example/ard.json",
		LicenseURL:  "https://cdn.acme.example/rsl.xml",
	}))
	robotsExplicit, ok := explicit.RobotsTXT("")
	if !ok {
		t.Fatal("explicit RobotsTXT returned false")
	}
	wantContains(t, robotsExplicit,
		"Agentmap: https://cdn.acme.example/ard.json\n",
		"License: https://cdn.acme.example/rsl.xml\n",
	)

	plain := newISOHost(
		WithSitemap(SitemapConfig{BaseURL: "https://acme.example"}),
		WithRobots(RobotsConfig{}),
		WithAgentReady(AgentReadyConfig{Title: "Acme"}),
	)
	plainRec := get(plain, "/")
	if strings.Contains(plainRec.Header().Get("Link"), `rel="ai-catalog"`) ||
		strings.Contains(plainRec.Header().Get("Link"), `rel="license"`) ||
		strings.Contains(plainRec.Body.String(), `rel="ard"`) ||
		strings.Contains(plainRec.Body.String(), `rel="license"`) {
		t.Error("ARD/RSL links emitted when not configured")
	}
	if plainRobots, _ := plain.RobotsTXT(""); strings.Contains(plainRobots, "Agentmap:") || strings.Contains(plainRobots, "License:") {
		t.Error("Agentmap or License emitted when ARD/RSL were not configured")
	}

	// AppConfig.BaseURL fallback via SetAppBaseURL + subpath + blank line after AllowAIBots: false.
	noAI := false
	appBaseHost := newISOHost(
		WithRobots(RobotsConfig{AgentmapURL: "https://evil.example/a\nDisallow: /secret"}),
		WithAgentReady(AgentReadyConfig{Title: "Acme", AllowAIBots: &noAI}),
	)
	appBaseHost.SetAppBaseURL("https://app.example")
	appBaseHost.SetRSLPath("/license.xml")
	appRobots, ok := appBaseHost.RobotsTXT("/sub")
	if !ok {
		t.Fatal("appBaseHost RobotsTXT returned false")
	}
	if strings.Contains(appRobots, "Disallow: /secret") {
		t.Errorf("robots.txt allowed newline directive injection:\n%s", appRobots)
	}
	wantContains(t, appRobots, "\n\nAgentmap: https://evil.example/a\nLicense: https://app.example/sub/license.xml\n")

	// Link header rejects delimiter injection in discovery paths and strips DEL/control bytes from markdownAlternate.
	appBaseHost.SetRSLPath(`/bad>;rel="evil"`)
	injRec := get(appBaseHost, "/")
	if strings.Contains(injRec.Header().Get("Link"), `rel="evil"`) || strings.Contains(injRec.Header().Get("Link"), `rel="license"`) {
		t.Errorf("Link header leaked injected RSL path: %q", injRec.Header().Get("Link"))
	}
	if got := markdownAlternate("/docs\r\n\x7f/page"); got != "/docs/page/llm.md" {
		t.Errorf("markdownAlternate kept control or DEL: %q", got)
	}
}
