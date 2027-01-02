package main

import (
	"cmp"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/sitesearch"
	"github.com/DonaldMurillo/gofastr/core-ui/seo"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/webmcp"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const (
	repoURL         = "https://github.com/DonaldMurillo/gofastr"
	hostSkillFile   = ".claude/skills/gofastr-host/SKILL.md"
	hostSkillPath   = "/.well-known/agent-skills/gofastr-host/SKILL.md"
	agentPluginPath = "/.well-known/agent-plugins/gofastr.zip"
)

func siteDomain() string {
	if u, err := url.Parse(publicURL()); err == nil {
		host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		if host == "localhost" || net.ParseIP(host) != nil {
			return "agent.localhost"
		}
		if host != "" {
			return host
		}
	}
	return "gofastr.dev"
}

func siteDIDAuthority() string {
	u, err := url.Parse(publicURL())
	if err != nil || u.Hostname() == "" {
		return siteDomain()
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || net.ParseIP(host) != nil {
		return "agent.localhost"
	}
	if p := u.Port(); p != "" && !((strings.EqualFold(u.Scheme, "https") && p == "443") || (strings.EqualFold(u.Scheme, "http") && p == "80")) {
		return host + "%3A" + p
	}
	return host
}

func llmsWhenToUse() string {
	return `Use GoFastr when you want to:

- build a web app in Go with server-rendered pages and no separate frontend build
- get database tables, a REST API and OpenAPI docs from one entity declaration
- ship one binary that runs on SQLite or Postgres
- give agents MCP tools that go through the same handlers and access checks as the HTTP API

Pick something else when most of the app runs in the browser, or when it needs components built for React or another JavaScript framework.

To start, read [Get started](/docs/get-started.md). To look something up, call ` + "`framework_docs_search`" + ` on the MCP server at ` + publicURL() + "/mcp" + ` (streamable HTTP). It needs no login.`
}

func llmsCLI() *uihost.CLIToolConfig {
	return &uihost.CLIToolConfig{Name: "gofastr", Install: installCommand(), Docs: "/docs/cli.md"}
}

// skillField reads one single-line field of a SKILL.md's frontmatter.
func skillField(skill, name string) string {
	_, rest, _ := strings.Cut(skill, "\n"+name+": ")
	value, _, _ := strings.Cut(rest, "\n")
	return strings.Trim(value, `"`)
}

func agentSkills() []framework.AgentSkillEntry {
	skill := mustProjectDoc(hostSkillFile)
	return []framework.AgentSkillEntry{{
		Name:        skillField(skill, "name"),
		Description: skillField(skill, "description"),
		URL:         publicURL() + hostSkillPath,
		Digest:      fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(skill))),
	}}
}

func mountAgentSkill(r *router.Router) {
	skill := []byte(mustProjectDoc(hostSkillFile))
	r.Get(hostSkillPath, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(skill)
	}))
}

func loadOptionalP256SigningKey(envVar string) crypto.Signer {
	raw := strings.TrimSpace(os.Getenv(envVar))
	if raw == "" {
		return nil
	}
	block, rest := pem.Decode([]byte(raw))
	if block != nil && block.Type == "EC PARAMETERS" {
		block, rest = pem.Decode(rest)
	}
	if block == nil {
		panic(fmt.Sprintf("site: %s is set but does not contain a valid PEM block", envVar))
	}
	if strings.TrimSpace(string(rest)) != "" {
		panic(fmt.Sprintf("site: %s contains unexpected trailing data after the PEM block", envVar))
	}
	if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		if key.Curve != elliptic.P256() {
			panic(fmt.Sprintf("site: %s must be an ECDSA P-256 private key", envVar))
		}
		return key
	}
	if anyKey, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		key, ok := anyKey.(*ecdsa.PrivateKey)
		if !ok || key.Curve != elliptic.P256() {
			panic(fmt.Sprintf("site: %s PKCS#8 key must be an ECDSA P-256 private key", envVar))
		}
		return key
	}
	panic(fmt.Sprintf("site: %s could not be parsed as an unencrypted ECDSA P-256 private key (SEC1 or PKCS#8)", envVar))
}

func siteAgentCardSigningKeys() []uihost.AgentCardSigningKey {
	if signer := loadOptionalP256SigningKey("GOFASTR_AGENT_CARD_SIGNING_KEY"); signer != nil {
		return []uihost.AgentCardSigningKey{{KeyID: "agent-card-key", Signer: signer}}
	}
	if signer := loadOptionalP256SigningKey("GOFASTR_ARD_SIGNING_KEY"); signer != nil {
		return []uihost.AgentCardSigningKey{{KeyID: "assertion-key", Signer: signer}}
	}
	return nil
}

func siteDIDWebConfig() framework.DIDWebConfig {
	return framework.DIDWebConfig{
		Services: []framework.DIDWebService{
			{ID: "#ai-catalog", Type: "AICatalog", ServiceEndpoint: publicURL() + framework.ARDCatalogPath},
			{ID: "#ard", Type: "AgenticResourceDiscovery", ServiceEndpoint: publicURL() + "/ard"},
			{ID: "#mcp", Type: "ModelContextProtocol", ServiceEndpoint: publicURL() + "/mcp"},
			{ID: "#nlweb", Type: "NLWeb", ServiceEndpoint: publicURL() + "/ask"},
		},
	}
}

func siteAgentPluginConfig() framework.AgentPluginConfig {
	skill := mustProjectDoc(hostSkillFile)
	ver := siteVersion
	if ver == "" || ver == "dev" {
		ver = "1.0.0"
	}
	return framework.AgentPluginConfig{
		Name:        "gofastr",
		DisplayName: "GoFastr",
		Version:     ver,
		Description: "GoFastr agent skill and Streamable HTTP MCP docs server packaged as a portable Agent Plugins 1.1.0 bundle.",
		Author:      &framework.AgentPluginAuthor{Name: "GoFastr Contributors", URL: publicURL()},
		Homepage:    publicURL(),
		Repository:  repoURL,
		License:     "MIT",
		Keywords:    []string{"go", "gofastr", "web-framework", "mcp", "ssr"},
		Skills: []framework.AgentPluginSkill{{
			Name:    skillField(skill, "name"),
			Content: skill,
		}},
		ArchivePath: agentPluginPath,
	}
}

func siteRSLConfig() framework.RSLConfig {
	return framework.RSLConfig{
		Path:       framework.RSLDefaultPath,
		MaxAgeDays: 30,
		Contents: []framework.RSLContent{{
			URL: "/",
			Licenses: []framework.RSLLicense{{
				PermitsUsage:   []string{"search", "ai-input"},
				ProhibitsUsage: []string{"ai-train"},
				Payment: &framework.RSLPayment{
					Type:     "attribution",
					Standard: "https://opensource.org/license/mit",
				},
			}},
			Copyright: "GoFastr Contributors",
			Terms:     publicURL() + "/license",
		}},
	}
}

func siteAuthMDConfig() framework.AuthMDConfig {
	return framework.AuthMDConfig{
		Markdown: fmt.Sprintf(`# Authentication — GoFastr Docs Site

All discovery, documentation, search, and MCP endpoints on %s are **public and read-only** — no API key, OAuth token, or login is required.

- MCP Streamable HTTP: %s/mcp
- ARD v1.0 Registry: %s/ard (POST /ard/search, POST /ard/explore, GET /ard/agents)
- NLWeb natural-language query: %s/ask (GET or POST)
- Markdown docs: %s/llms.txt, %s/llms-full.txt, %s/docs/<topic>.md
- Portable Agent Plugin: %s/plugin.json and %s%s
`, publicURL(), publicURL(), publicURL(), publicURL(), publicURL(), publicURL(), publicURL(), publicURL(), publicURL(), agentPluginPath),
	}
}

func siteAPICatalog() []framework.APICatalogEntry {
	return []framework.APICatalogEntry{
		{
			Anchor:      "/mcp",
			Service:     "/mcp",
			ServiceDesc: "/.well-known/mcp/server-card.json",
			DescType:    framework.ARDTypeMCPServerCard,
			ServiceDoc:  "/docs/mcp",
			Status:      "/readyz",
		},
		{
			Anchor:      "/ard",
			Service:     "/ard/search",
			ServiceDesc: framework.ARDCatalogPath,
			DescType:    framework.ARDCatalogMediaType,
			ServiceDoc:  "/docs/agent-ready",
			Status:      "/readyz",
		},
		{
			Anchor:     "/ask",
			Service:    "/ask",
			ServiceDoc: "/docs/agent-ready",
			Status:     "/readyz",
		},
	}
}

func siteNLWebConfig(search *sitesearch.Battery) framework.NLWebConfig {
	domain := siteDomain()
	return framework.NLWebConfig{
		Path: framework.NLWebDefaultPath,
		Site: domain,
		Query: func(ctx context.Context, req framework.NLWebRequest) ([]framework.NLWebResult, error) {
			idx, err := search.Index(ctx)
			if err != nil {
				return nil, err
			}
			hits := idx.Search(cmp.Or(req.DecontextualizedQuery, req.Query), 10)
			var maxScore int64
			for _, h := range hits {
				maxScore = max(maxScore, h.Score)
			}
			out := make([]framework.NLWebResult, 0, len(hits))
			for _, h := range hits {
				out = append(out, siteNLWebResult(domain, h, maxScore))
			}
			return out, nil
		},
	}
}

func siteNLWebResult(domain string, h sitesearch.Result, maxScore int64) framework.NLWebResult {
	var excerpt strings.Builder
	for _, seg := range h.Excerpt {
		excerpt.WriteString(seg.Text)
	}
	score := 50
	if maxScore > 0 {
		score = max(1, int((h.Score*100)/maxScore))
	}
	schemaType := "WebPage"
	if strings.HasPrefix(h.URL, "/docs/") || strings.HasPrefix(h.URL, "/components/") || strings.HasPrefix(h.URL, "/headless/") {
		schemaType = "TechArticle"
	}
	absURL := publicURL() + h.URL
	desc := strings.TrimSpace(excerpt.String())
	return framework.NLWebResult{
		URL:         absURL,
		Name:        h.Title,
		Site:        domain,
		Score:       score,
		Description: desc,
		SchemaObject: map[string]any{
			"@context":    "https://schema.org",
			"@type":       schemaType,
			"name":        h.Title,
			"url":         absURL,
			"description": desc,
		},
	}
}

func mountSiteWebMCP(r *router.Router, host *uihost.UIHost) {
	wm := webmcp.New(
		webmcp.WithInstructions("Use search_docs to search GoFastr documentation and pages, or list_agent_resources to inspect published ARD resources."),
	)
	for _, tool := range []webmcp.Tool{
		{
			Name:         "search_docs",
			Title:        "Search GoFastr docs",
			Description:  "Search GoFastr framework documentation, components, and guides using natural-language queries.",
			Method:       http.MethodGet,
			Path:         "/ask",
			ReadOnlyHint: true,
			InputSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"query": {"type": "string", "description": "Natural-language search query"}
				},
				"required": ["query"]
			}`),
		},
		{
			Name:         "list_agent_resources",
			Title:        "List GoFastr ARD resources",
			Description:  "List all published Agentic Resource Discovery (ARD v1.0) resources on " + siteDomain() + ".",
			Method:       http.MethodGet,
			Path:         "/ard/agents",
			ReadOnlyHint: true,
			InputSchema:  json.RawMessage(`{"type": "object", "properties": {}}`),
		},
	} {
		if err := wm.Register(tool); err != nil {
			panic(fmt.Errorf("site: register webmcp tool %s: %w", tool.Name, err))
		}
	}
	if _, err := wm.Mount(r, host); err != nil {
		panic(fmt.Errorf("site: mount webmcp: %w", err))
	}
}

func ardConfig() framework.ARDConfig {
	domain := siteDomain()
	skills := agentSkills()
	entries := []framework.ARDEntry{
		{
			Identifier:   "urn:air:" + domain + ":mcp/docs",
			DisplayName:  "GoFastr Docs MCP Server",
			Type:         framework.ARDTypeMCPServerCard,
			URL:          "/.well-known/mcp/server-card.json",
			Capabilities: []string{"framework_docs_list", "framework_docs_get", "framework_docs_search"},
			Description:  "Streamable HTTP MCP server exposing GoFastr framework documentation search, topic listing, and full reference docs without login.",
			Tags:         []string{"go", "web-framework", "documentation", "mcp"},
			RepresentativeQueries: []string{
				"how do I declare an entity with REST CRUD and OpenAPI in GoFastr",
				"search GoFastr framework documentation for authentication and sessions",
				"how does progressive hydration and islands work in GoFastr",
				"list available GoFastr UI components and batteries",
			},
		},
		{
			Identifier:  "urn:air:" + domain + ":agent/gofastr",
			DisplayName: "GoFastr Agent",
			Type:        framework.ARDTypeA2AAgentCard,
			URL:         "/.well-known/agent-card.json",
			Description: "A2A Agent Card for the GoFastr docs site and MCP tools.",
			Tags:        []string{"go", "web-framework", "a2a", "mcp"},
			RepresentativeQueries: []string{
				"find the GoFastr agent card and MCP interface",
				"connect an AI agent to GoFastr documentation tools",
				"discover GoFastr capabilities over A2A or MCP",
			},
		},
		{
			Identifier:  "urn:air:" + domain + ":plugin/gofastr",
			DisplayName: "GoFastr Agent Plugin",
			Type:        framework.ARDTypeAgentPluginsZip,
			URL:         agentPluginPath,
			Description: "Portable Agent Plugins 1.1.0 ZIP bundle packaging GoFastr's host skill and Streamable HTTP MCP server configuration.",
			Tags:        []string{"go", "gofastr", "agent-plugin", "mcp", "skills"},
			RepresentativeQueries: []string{
				"install the GoFastr agent plugin with skills and MCP server",
				"download a portable GoFastr plugin bundle for coding agents",
				"configure GoFastr skills and docs MCP in one plugin package",
			},
		},
		{
			Identifier:  "urn:air:" + domain + ":registry/gofastr",
			DisplayName: "GoFastr ARD Registry",
			Type:        framework.ARDTypeAIRegistry,
			URL:         "/ard",
			Description: "Agentic Resource Discovery (ARD v1.0) search, explore, and listing endpoints for GoFastr's published agentic resources.",
			Tags:        []string{"ard", "registry", "discovery", "gofastr"},
			RepresentativeQueries: []string{
				"search GoFastr published MCP servers, agent cards, and skills",
				"list all agentic resources hosted on " + domain,
				"query the GoFastr ARD discovery registry",
			},
		},
	}
	if len(skills) > 0 {
		sk := skills[0]
		entries = append(entries, framework.ARDEntry{
			Identifier:  "urn:air:" + domain + ":skill/" + sk.Name,
			DisplayName: sk.Name,
			Type:        framework.ARDTypeAgentSkillsMD,
			URL:         hostSkillPath,
			Description: sk.Description,
			Digest:      sk.Digest,
			Tags:        []string{"go", "gofastr", "agent-skill", "web-framework"},
			RepresentativeQueries: []string{
				"build a full-stack Go web application using GoFastr conventions",
				"add GoFastr screens, entities, batteries, and migrations in a host app",
				"follow GoFastr agent skill rules for zero-CSS UI and scoped CRUD",
			},
		})
	}
	cfg := framework.ARDConfig{
		Publisher: domain,
		Host: &framework.ARDHost{
			DisplayName:      "GoFastr",
			Identifier:       "did:web:" + siteDIDAuthority(),
			DocumentationURL: "/docs/",
			LogoURL:          "/__gofastr/icons/icon-512.png",
		},
		RegistryPath: "/ard",
		Entries:      entries,
	}
	if signer := loadOptionalP256SigningKey("GOFASTR_ARD_SIGNING_KEY"); signer != nil {
		cfg.SigningKey = &framework.ARDSigningKey{
			KeyID:        "assertion-key",
			Signer:       signer,
			ExpiresAfter: 24 * time.Hour,
		}
	}
	return cfg
}

func (*HomeScreen) ScreenSchema(context.Context) []seo.Thing {
	software := seo.NewSoftwareApplication()
	software.Name = "GoFastr"
	software.Description = homeDescription
	software.URL = publicURL()
	software.Image = publicURL() + shareImagePath
	software.ApplicationCategory = "DeveloperApplication"
	software.OperatingSystem = "macOS, Linux, Windows"
	software.ProgrammingLanguage = "Go"
	software.CodeRepository = repoURL
	software.License = publicURL() + "/license"
	if siteVersion != "dev" {
		software.SoftwareVersion = siteVersion
	}
	offer := seo.NewOffer()
	offer.Price, offer.PriceCurrency = "0", "USD"
	software.Offers = &offer

	website := seo.NewWebSite()
	website.Name, website.URL = "GoFastr", publicURL()
	search := seo.NewSearchAction(publicURL() + "/search?q={search_term_string}")
	website.PotentialAction = &search
	return []seo.Thing{software, website}
}
