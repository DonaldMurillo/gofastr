package uihost

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	stdhtml "html"
	"log"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mediatype"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/redirecturl"
)

// AgentReadyConfig configures the WithAgentReady bundle; the zero value
// installs nothing.
type AgentReadyConfig struct {
	BaseURL            string           // canonical origin; empty derives it per request
	Title              string           // the /llms.txt H1 and the card's name fallback
	Summary            string           // the /llms.txt lede and the card's description fallback
	Sections           []LLMsTxtSection // nil links /llm-pages.md when WithPublicLLMMD is on
	FullText           string           // served verbatim at /llms-full.txt
	FullTextFunc       func() string    // lazy alternative to FullText; built once on first /llms-full.txt request
	AgentCard          *AgentCardConfig // nil derives a card from Title and Summary
	AllowAIBots        *bool            // adds an allow or deny robots.txt block for AI crawlers
	ContentSignals     string           // a robots.txt Content-Signal value, e.g. "ai-train=no"
	LinkHeaders        *bool            // discovery Link headers on HTML pages; nil means on
	OpenAPIEndpoint    string           // advertised as Link rel="service-desc" and in /llms.txt
	ContentNegotiation *bool            // markdown for Accept: text/markdown; nil means off
	WhenToUse          string           // the /llms.txt "## When to use" section
	CLI                *CLIToolConfig   // the /llms.txt "## CLI" section
}

// CLIToolConfig describes the official CLI advertised in /llms.txt.
type CLIToolConfig struct {
	Name    string // binary or package name
	Install string // copy-paste install command
	Docs    string // optional docs URL
}

// LLMsTxtSection is one H2 file-list section of /llms.txt.
type LLMsTxtSection struct {
	Title string // "Optional" is the spec's skippable-context section
	Links []LLMsTxtLink
}

// LLMsTxtLink is one entry in an /llms.txt section.
type LLMsTxtLink struct {
	Name  string // hyperlink text
	URL   string // absolute or root-relative URL
	Notes string // optional text after the colon
}

// AgentCardConfig configures the A2A v1.0 card at
// /.well-known/agent-card.json.
type AgentCardConfig struct {
	Name               string                         // defaults to "GoFastr Agent"
	Description        string                         // short summary
	Version            string                         // defaults to "1.0.0"
	URL                string                         // absolute service URL; empty uses the base URL
	MCPEndpoint        string                         // advertised as the JSON-RPC interface and a default "mcp" skill
	A2AEndpoint        string                         // advertised instead of MCPEndpoint; turns streaming and push on
	Skills             []AgentSkill                   // pass app.A2ASkills() with an A2AEndpoint
	Streaming          bool                           // the card's streaming capability
	PushNotifications  bool                           // the card's pushNotifications capability
	SecuritySchemes    map[string]AgentSecurityScheme // emitted as securitySchemes; nil omits it
	DefaultInputModes  []string                       // defaults to ["text/plain"]
	DefaultOutputModes []string                       // defaults to ["text/plain"]
	SigningKeys        []AgentCardSigningKey          // signs the card; needs a configured BaseURL or mount panics
}

// AgentSkill is one A2A AgentSkill; description and tags are always
// emitted, as "" and [] when unset.
type AgentSkill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Examples    []string `json:"examples,omitempty"`
	InputModes  []string `json:"inputModes,omitempty"`
	OutputModes []string `json:"outputModes,omitempty"`
}

// MarshalJSON serializes tags as [] when nil instead of null.
func (s AgentSkill) MarshalJSON() ([]byte, error) {
	type plain AgentSkill
	if s.Tags == nil {
		s.Tags = []string{}
	}
	return json.Marshal(plain(s))
}

// AgentSecurityScheme is one OpenAPI-style security scheme, emitted as given.
type AgentSecurityScheme map[string]any

// WithAgentReady turns on the agent-discovery surface in one call. It
// merges with the granular options (WithLLMsTxt, WithAgentCard,
// WithMarkdownNegotiation, WithAgentLinkHeaders) in either order; a field
// the bundle sets wins.
func WithAgentReady(cfg AgentReadyConfig) Option {
	ar := buildAgentReadyConfig(cfg)
	return func(ds *UIHost) {
		if ar.isEmpty() {
			return
		}
		mergeAgentReady(ds.ensureAgentReady(), ar, cfg)
	}
}

func buildAgentReadyConfig(cfg AgentReadyConfig) *agentReadyConfig {
	ar := &agentReadyConfig{
		baseURL:        cfg.BaseURL,
		openAPI:        cfg.OpenAPIEndpoint,
		fullTxt:        cfg.FullText,
		fullTxtFn:      cfg.FullTextFunc,
		contentSignals: cfg.ContentSignals,
		linkHeaders:    cfg.LinkHeaders == nil || *cfg.LinkHeaders,
	}
	if cfg.Title != "" || cfg.Summary != "" || cfg.Sections != nil || cfg.WhenToUse != "" || cfg.CLI != nil {
		ar.llms = &llmsCfg{title: cfg.Title, summary: cfg.Summary, sections: cfg.Sections, whenToUse: cfg.WhenToUse, cli: cfg.CLI}
	}
	if cfg.AgentCard != nil {
		ar.card = cfg.AgentCard
	} else if cfg.Title != "" {
		ar.card = &AgentCardConfig{Name: cfg.Title, Description: cfg.Summary}
	}
	if cfg.AllowAIBots != nil {
		b := *cfg.AllowAIBots
		ar.allowAIBots = &b
	}
	if cfg.ContentNegotiation != nil {
		ar.contentNeg = *cfg.ContentNegotiation
	}
	return ar
}

func (ar *agentReadyConfig) isEmpty() bool {
	return ar.llms == nil && ar.card == nil && ar.allowAIBots == nil &&
		ar.baseURL == "" && !ar.contentNeg && ar.openAPI == "" && ar.contentSignals == "" && !ar.hasFullText()
}

func mergeAgentReady(cur, ar *agentReadyConfig, cfg AgentReadyConfig) {
	cur.baseURL = cmp.Or(ar.baseURL, cur.baseURL)
	cur.openAPI = cmp.Or(ar.openAPI, cur.openAPI)
	cur.contentSignals = cmp.Or(ar.contentSignals, cur.contentSignals)
	if ar.llms != nil {
		cur.llms = mergeLLMsCfg(cur.llms, ar.llms)
	}
	if ar.card != nil {
		cur.card = mergeAgentCardCfg(cur.card, ar.card)
	}
	if ar.allowAIBots != nil {
		cur.allowAIBots = ar.allowAIBots
	}
	if cfg.LinkHeaders != nil {
		cur.linkHeaders = *cfg.LinkHeaders
	} else {
		cur.linkHeaders = cur.linkHeaders || ar.linkHeaders
	}
	if cfg.ContentNegotiation != nil {
		cur.contentNeg = *cfg.ContentNegotiation
	}
	if ar.hasFullText() {
		cur.fullTxt, cur.fullTxtFn = ar.fullTxt, ar.fullTxtFn
	}
}

func (ds *UIHost) ensureAgentReady() *agentReadyConfig {
	if ds.agentReady == nil {
		ds.agentReady = &agentReadyConfig{}
	}
	ds.mountAgentReadyFn = ds.mountAgentReady
	ds.writeAgentLinksFn = ds.writeAgentLinkHeaders
	ds.serveMarkdownPageFn = ds.serveMarkdownForPage
	return ds.agentReady
}

func mergeLLMsCfg(previous, next *llmsCfg) *llmsCfg {
	merged := *next
	if previous != nil {
		merged.title = cmp.Or(merged.title, previous.title)
		merged.summary = cmp.Or(merged.summary, previous.summary)
		merged.whenToUse = cmp.Or(merged.whenToUse, previous.whenToUse)
		if merged.sections == nil {
			merged.sections = previous.sections
		}
		if merged.cli == nil {
			merged.cli = previous.cli
		}
	}
	return &merged
}

func mergeAgentCardCfg(previous, next *AgentCardConfig) *AgentCardConfig {
	merged := *next
	if previous != nil {
		merged.Name = cmp.Or(merged.Name, previous.Name)
		merged.Description = cmp.Or(merged.Description, previous.Description)
		merged.Version = cmp.Or(merged.Version, previous.Version)
		merged.URL = cmp.Or(merged.URL, previous.URL)
		merged.MCPEndpoint = cmp.Or(merged.MCPEndpoint, previous.MCPEndpoint)
		merged.A2AEndpoint = cmp.Or(merged.A2AEndpoint, previous.A2AEndpoint)
		merged.Streaming = merged.Streaming || previous.Streaming
		merged.PushNotifications = merged.PushNotifications || previous.PushNotifications
		if merged.Skills == nil {
			merged.Skills = previous.Skills
		}
		if merged.SecuritySchemes == nil {
			merged.SecuritySchemes = previous.SecuritySchemes
		}
		if merged.DefaultInputModes == nil {
			merged.DefaultInputModes = previous.DefaultInputModes
		}
		if merged.DefaultOutputModes == nil {
			merged.DefaultOutputModes = previous.DefaultOutputModes
		}
		if merged.SigningKeys == nil {
			merged.SigningKeys = previous.SigningKeys
		}
	}
	return &merged
}

// WithLLMsTxt serves /llms.txt from the given title, summary, and sections.
func WithLLMsTxt(title, summary string, sections []LLMsTxtSection) Option {
	return func(ds *UIHost) {
		ds.ensureAgentReady().llms = &llmsCfg{title: title, summary: summary, sections: sections}
	}
}

// WithLLMsFullTxt serves the given markdown verbatim at /llms-full.txt.
func WithLLMsFullTxt(content string) Option {
	return func(ds *UIHost) { cur := ds.ensureAgentReady(); cur.fullTxt, cur.fullTxtFn = content, nil }
}

// WithAgentCard serves /.well-known/agent-card.json.
func WithAgentCard(cfg AgentCardConfig) Option {
	return func(ds *UIHost) { cc := cfg; ds.ensureAgentReady().card = &cc }
}

// WithMarkdownNegotiation serves a page's markdown if explicitly accepted
// with at least as much weight as HTML; it needs WithPublicLLMMD.
func WithMarkdownNegotiation() Option {
	return func(ds *UIHost) { ds.ensureAgentReady().contentNeg = true }
}

// WithAgentLinkHeaders adds Link headers naming the configured discovery
// documents to HTML pages.
func WithAgentLinkHeaders() Option {
	return func(ds *UIHost) { ds.ensureAgentReady().linkHeaders = true }
}

// SetAppBaseURL forwards framework.AppConfig.BaseURL as a fallback pinned origin
// for robots.txt and discovery headers when UIHost has no explicit BaseURL.
func (ds *UIHost) SetAppBaseURL(base string) {
	ds.discoveryMu.Lock()
	ds.appBaseURL = base
	ds.discoveryMu.Unlock()
}

func (ds *UIHost) getAppBaseURL() string {
	ds.discoveryMu.RLock()
	defer ds.discoveryMu.RUnlock()
	return ds.appBaseURL
}

// SetMCPManifestPath names the served MCP manifest for the discovery
// links; an empty path omits the link.
func (ds *UIHost) SetMCPManifestPath(path string) {
	ds.discoveryMu.Lock()
	ds.mcpManifestPath = path
	ds.discoveryMu.Unlock()
}

func (ds *UIHost) getMCPManifestPath() string {
	ds.discoveryMu.RLock()
	defer ds.discoveryMu.RUnlock()
	return ds.mcpManifestPath
}

// SetARDManifestPaths names the served ARD v1.0 well-known paths (typically
// "/.well-known/ai-catalog.json" and "/.well-known/ard.json") so the host
// emits rel="ai-catalog" and rel="ard" Link headers, HTML <link> elements,
// and the robots.txt Agentmap directive when configured.
func (ds *UIHost) SetARDManifestPaths(aiCatalogPath, ardPath string) {
	ds.discoveryMu.Lock()
	ds.ardCatalogPath = aiCatalogPath
	ds.ardPath = ardPath
	ds.discoveryMu.Unlock()
}

func (ds *UIHost) getARDManifestPaths() (string, string) {
	ds.discoveryMu.RLock()
	defer ds.discoveryMu.RUnlock()
	return ds.ardCatalogPath, ds.ardPath
}

// SetRSLPath names the served RSL 1.0 XML license path (typically
// "/license.xml") so the host emits rel="license" Link headers, HTML <link>
// elements, and the robots.txt License directive when configured.
func (ds *UIHost) SetRSLPath(path string) {
	ds.discoveryMu.Lock()
	ds.rslPath = path
	ds.discoveryMu.Unlock()
}

func (ds *UIHost) getRSLPath() string {
	ds.discoveryMu.RLock()
	defer ds.discoveryMu.RUnlock()
	return ds.rslPath
}

// AgentCardSummary reports the configured A2A agent card's metadata for
// cross-layer discovery (such as framework.WithARD).
func (ds *UIHost) AgentCardSummary() (name, desc, version string, ok bool) {
	if ds.agentReady == nil || ds.agentReady.card == nil {
		return "", "", "", false
	}
	c := ds.agentReady.card
	return cmp.Or(c.Name, "GoFastr Agent"), c.Description, cmp.Or(c.Version, "1.0.0"), true
}

// AgentCardSigned reports whether the UIHost serves a signed A2A agent card
// with a companion /.well-known/jwks.json endpoint.
func (ds *UIHost) AgentCardSigned() bool {
	return ds != nil && ds.agentReady != nil && ds.agentReady.card != nil && len(ds.agentReady.card.SigningKeys) > 0
}

func (ds *UIHost) ardHeadLinks() []string {
	catPath, ardPath := ds.getARDManifestPaths()
	rslPath := ds.getRSLPath()
	var out []string
	if catPath != "" && isSafeHeadURL(catPath) {
		out = append(out, fmt.Sprintf(`<link rel="ai-catalog" type="application/ai-catalog+json" href="%s">`, stdhtml.EscapeString(catPath)))
	}
	if ardPath != "" && isSafeHeadURL(ardPath) {
		out = append(out, fmt.Sprintf(`<link rel="ard" type="application/ai-catalog+json" href="%s">`, stdhtml.EscapeString(ardPath)))
	}
	if rslPath != "" && isSafeHeadURL(rslPath) {
		out = append(out, fmt.Sprintf(`<link rel="license" type="application/rsl+xml" href="%s">`, stdhtml.EscapeString(rslPath)))
	}
	return out
}

type agentReadyConfig struct {
	baseURL        string
	llms           *llmsCfg
	card           *AgentCardConfig
	allowAIBots    *bool
	linkHeaders    bool
	contentNeg     bool
	openAPI        string
	contentSignals string
	fullTxt        string
	fullTxtFn      func() string
	fullTxtOnce    sync.Once
	signing        *agentCardSigning
}

func (c *agentReadyConfig) hasFullText() bool {
	return c.fullTxt != "" || c.fullTxtFn != nil
}

func (c *agentReadyConfig) resolveFullText() string {
	if c.fullTxtFn != nil {
		c.fullTxtOnce.Do(func() {
			c.fullTxt = c.fullTxtFn()
		})
	}
	return c.fullTxt
}

type llmsCfg struct {
	title     string
	summary   string
	sections  []LLMsTxtSection
	whenToUse string
	cli       *CLIToolConfig
}

func (ds *UIHost) mountAgentReady(r *router.Router) {
	if ds.agentReady == nil {
		return
	}
	if ds.agentReady.llms != nil {
		r.Get("/llms.txt", http.HandlerFunc(ds.handleLLMsTxt))
	}
	if ds.agentReady.hasFullText() {
		r.Get("/llms-full.txt", http.HandlerFunc(ds.handleLLMsFullTxt))
	}
	if ds.agentReady.card != nil {
		if len(ds.agentReady.card.SigningKeys) > 0 {
			keys, err := resolveSigningKeys(ds.agentReady.card.SigningKeys)
			if err != nil {
				panic(err)
			}
			base := ds.pinnedBaseURL()
			if base == "" {
				panic("uihost: agent card signing requires an explicit BaseURL " +
					"(WithAgentReady{BaseURL: ...} or WithSitemap{BaseURL: ...}): a signed " +
					"card whose URLs derive from the request Host header would hand an " +
					"attacker a validly-signed card pointing at their own host. Pin the " +
					"origin, or drop SigningKeys to serve an unsigned card.")
			}
			ds.agentReady.signing = &agentCardSigning{keys: keys, jwksURL: base + jwksPath}
			r.Get(jwksPath, http.HandlerFunc(ds.handleJWKS))
		}
		r.Get("/.well-known/agent-card.json", http.HandlerFunc(ds.handleAgentCard))
	}
}

func (ds *UIHost) handleLLMsTxt(w http.ResponseWriter, req *http.Request) {
	cfg := ds.agentReady.llms
	if cfg == nil {
		http.NotFound(w, req)
		return
	}
	writeText(w, "text/plain; charset=utf-8", "no-cache", renderLLMsTxt(cfg, ds))
}

func (ds *UIHost) handleLLMsFullTxt(w http.ResponseWriter, req *http.Request) {
	full := ds.agentReady.resolveFullText()
	if full == "" {
		http.NotFound(w, req)
		return
	}
	writeText(w, "text/plain; charset=utf-8", "no-cache", full)
}

func renderLLMsTxt(cfg *llmsCfg, ds *UIHost) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", cmp.Or(cfg.title, "GoFastr Application"))
	if cfg.summary != "" {
		for line := range strings.SplitSeq(strings.TrimSpace(cfg.summary), "\n") {
			fmt.Fprintf(&b, "> %s\n", line)
		}
		b.WriteString("\n")
	}
	if cfg.whenToUse != "" {
		fmt.Fprintf(&b, "## When to use\n\n%s\n\n", strings.TrimSpace(cfg.whenToUse))
	}
	sections := cfg.sections
	if len(sections) == 0 {
		sections = defaultLLMsSections(ds)
	}
	renderLLMsSections(&b, sections)
	renderLLMsCLI(&b, cfg.cli)
	renderLLMsAutoLinks(&b, ds)
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func renderLLMsSections(b *strings.Builder, sections []LLMsTxtSection) {
	for _, sec := range sections {
		fmt.Fprintf(b, "## %s\n\n", sec.Title)
		for _, l := range sec.Links {
			if l.Notes != "" {
				fmt.Fprintf(b, "- [%s](%s): %s\n", l.Name, l.URL, l.Notes)
			} else {
				fmt.Fprintf(b, "- [%s](%s)\n", l.Name, l.URL)
			}
		}
		b.WriteString("\n")
	}
}

func renderLLMsCLI(b *strings.Builder, cli *CLIToolConfig) {
	if cli == nil || cli.Install == "" {
		return
	}
	if cli.Name != "" {
		fmt.Fprintf(b, "## CLI\n\nInstall `%s`:\n\n", cli.Name)
	} else {
		b.WriteString("## CLI\n\nInstall:\n\n")
	}
	fmt.Fprintf(b, "```sh\n%s\n```\n\n", cli.Install)
	if cli.Docs != "" {
		fmt.Fprintf(b, "Docs: [CLI documentation](%s)\n\n", cli.Docs)
	}
}

func renderLLMsAutoLinks(b *strings.Builder, ds *UIHost) {
	if ds == nil || ds.agentReady == nil {
		return
	}
	if ep := ds.agentReady.openAPI; ep != "" && !strings.Contains(b.String(), ep) {
		fmt.Fprintf(b, "## API\n\n- [OpenAPI spec](%s): machine-readable API catalog\n\n", ep)
	}
	if ds.agentReady.card == nil || ds.agentReady.card.MCPEndpoint == "" {
		return
	}
	if strings.Contains(b.String(), ds.agentReady.card.MCPEndpoint) {
		return
	}
	fmt.Fprintf(b, "## MCP\n\n- [MCP endpoint](%s): Streamable HTTP JSON-RPC tool surface\n",
		ds.agentReady.card.MCPEndpoint)
	if mcpManifest := ds.getMCPManifestPath(); mcpManifest != "" && !strings.Contains(b.String(), mcpManifest) {
		fmt.Fprintf(b, "- [MCP manifest](%s): well-known discovery manifest\n", mcpManifest)
	}
	b.WriteString("\n")
}

func defaultLLMsSections(ds *UIHost) []LLMsTxtSection {
	if !ds.pageDocsOn() {
		return nil
	}
	return []LLMsTxtSection{{
		Title: "Docs",
		Links: []LLMsTxtLink{{
			Name:  "Documentation index",
			URL:   "/llm-pages.md",
			Notes: "Markdown index of every screen + its per-screen /llm.md doc",
		}},
	}}
}

func (ds *UIHost) handleAgentCard(w http.ResponseWriter, req *http.Request) {
	cfg := ds.agentReady.card
	if cfg == nil {
		http.NotFound(w, req)
		return
	}
	base := ds.resolveBaseURL(req)
	if ds.agentReady.signing == nil {
		if staticBase, _ := req.Context().Value(staticBasePathKey{}).(string); staticBase != "" {
			base = redirecturl.JoinBase(base, staticBase)
		}
	}
	doc := buildAgentCard(cfg, base)
	if ds.agentReady.signing != nil {
		sigs, err := signAgentCard(doc, ds.agentReady.signing)
		if err != nil {
			log.Printf("uihost: agent card signing failed: %v", err)
			writeInternalErr(w, req)
			return
		}
		doc["signatures"] = sigs
	}
	if !ds.baseURLPinned() {
		w.Header().Add("Vary", "Host")
		w.Header().Add("Vary", "X-Forwarded-Proto")
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		slog.Warn("uihost: encode agent card", "error", err)
		writeInternalErr(w, req)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeBytes(w, "application/json; charset=utf-8", "no-cache", append(b, '\n'))
}

func buildAgentCard(cfg *AgentCardConfig, baseURL string) map[string]any {
	in, out := []string{"text/plain"}, []string{"text/plain"}
	if len(cfg.DefaultInputModes) > 0 {
		in = cfg.DefaultInputModes
	}
	if len(cfg.DefaultOutputModes) > 0 {
		out = cfg.DefaultOutputModes
	}
	skills := cfg.Skills
	if len(skills) == 0 && cfg.MCPEndpoint != "" {
		skills = []AgentSkill{{
			ID:          "mcp",
			Name:        "Model Context Protocol tools",
			Description: "Call the server's MCP tools over JSON-RPC at " + cfg.MCPEndpoint,
			Tags:        []string{"mcp", "tools"},
		}}
	}
	if skills == nil {
		skills = []AgentSkill{}
	}
	streaming, push := cfg.Streaming || cfg.A2AEndpoint != "", cfg.PushNotifications || cfg.A2AEndpoint != ""
	ifaceURL := cmp.Or(cfg.URL, baseURL)
	if ep := cmp.Or(cfg.A2AEndpoint, cfg.MCPEndpoint); ep != "" {
		ifaceURL = strings.TrimRight(baseURL, "/") + ep
	}
	doc := map[string]any{
		"name":               cmp.Or(cfg.Name, "GoFastr Agent"),
		"description":        cfg.Description,
		"version":            cmp.Or(cfg.Version, "1.0.0"),
		"capabilities":       map[string]bool{"streaming": streaming, "pushNotifications": push},
		"skills":             skills,
		"defaultInputModes":  in,
		"defaultOutputModes": out,
		"supportedInterfaces": []map[string]any{{
			"url": ifaceURL, "protocolBinding": "JSONRPC", "protocolVersion": "1.0",
		}},
	}
	if len(cfg.SecuritySchemes) > 0 {
		doc["securitySchemes"] = cfg.SecuritySchemes
	}
	return doc
}

func (ds *UIHost) discoveryBaseURL() string {
	if base := ds.pinnedBaseURL(); base != "" {
		return base
	}
	return strings.TrimRight(ds.getAppBaseURL(), "/")
}

func (ds *UIHost) resolveBaseURL(req *http.Request) string {
	if base := ds.discoveryBaseURL(); base != "" {
		return base
	}
	scheme, _ := clientip.Scheme(req, ds.trustedFor(req))
	return scheme + "://" + req.Host
}

func (ds *UIHost) trustedFor(req *http.Request) clientip.Proxies {
	if !ds.proxies.Empty() {
		return ds.proxies
	}
	if req == nil {
		return clientip.Proxies{}
	}
	return clientip.TrustedFrom(req.Context())
}

func (ds *UIHost) requestCtx(ctx context.Context, req *http.Request) context.Context {
	if !ds.proxies.Empty() {
		ctx = clientip.WithTrusted(ctx, ds.proxies)
	}
	return app.WithRequest(ctx, req)
}

func (ds *UIHost) baseURLPinned() bool { return ds.discoveryBaseURL() != "" }

type acceptPreference struct {
	quality     float64
	specificity int
}

type acceptPreferences struct {
	html, markdown, json, problemJSON acceptPreference
}

func readAcceptPreferences(r *http.Request) acceptPreferences {
	var prefs acceptPreferences
	for _, field := range r.Header.Values("Accept") {
		for mediaRange := range mediatype.AcceptRanges(field) {
			mediaType, params, err := mime.ParseMediaType(mediaRange)
			if err != nil {
				continue
			}
			var best *acceptPreference
			var specificity int
			switch mediaType {
			case "text/markdown":
				best, specificity = &prefs.markdown, 6
				delete(params, "variant")
			case "application/json":
				best, specificity = &prefs.json, 6
			case "application/problem+json":
				best, specificity = &prefs.problemJSON, 6
			case "text/html":
				best, specificity = &prefs.html, 6
			case "text/*":
				best, specificity = &prefs.html, 4
			case "*/*":
				best, specificity = &prefs.html, 2
			default:
				continue
			}
			quality := 1.0
			if q, ok := params["q"]; ok {
				quality, err = strconv.ParseFloat(q, 64)
				if err != nil || !(quality >= 0 && quality <= 1) {
					continue
				}
				delete(params, "q")
			}
			if len(params) > 0 && !strings.HasPrefix(mediaType, "application/") {
				if len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8") {
					continue
				}
				specificity++
			}
			if specificity > best.specificity || (specificity == best.specificity && quality > best.quality) {
				*best = acceptPreference{quality, specificity}
			}
		}
	}
	return prefs
}

func (p acceptPreferences) prefersMarkdown() bool {
	return p.markdown.quality > 0 && p.markdown.quality >= p.html.quality
}

func (p acceptPreferences) prefersProblemJSON(markdownAvailable bool) bool {
	problem := p.problemJSON.quality
	if p.problemJSON.specificity == 0 {
		problem = p.json.quality
	}
	return problem > 0 && problem >= p.html.quality &&
		(!markdownAvailable || problem >= p.markdown.quality)
}

func acceptsMarkdown(r *http.Request) bool {
	return readAcceptPreferences(r).prefersMarkdown()
}

func acceptsProblemJSON(r *http.Request) bool {
	return readAcceptPreferences(r).prefersProblemJSON(false)
}

func hasDisallowedLinkChar(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c == 0x7f || c == '<' || c == '>' || c == ';' || c == ',' || c == '"' {
			return true
		}
	}
	return false
}

func safeLinkTarget(base, target string) string {
	if target == "" || hasDisallowedLinkChar(target) {
		return ""
	}
	if strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//") {
		return base + target
	}
	if isSafeHeadURL(target) &&
		((len(target) >= 8 && strings.EqualFold(target[:8], "https://")) ||
			(len(target) >= 7 && strings.EqualFold(target[:7], "http://"))) {
		return target
	}
	return ""
}

func appendSafeLink(links []string, base, target, format string) []string {
	if u := safeLinkTarget(base, target); u != "" {
		return append(links, fmt.Sprintf(format, u))
	}
	return links
}

func (ds *UIHost) coreAgentLinks(base string) []string {
	var links []string
	if ds.sitemapConfig != nil {
		links = append(links, fmt.Sprintf(`<%s/sitemap.xml>; rel="sitemap"; type="application/xml"`, base))
	}
	if ds.agentReady.llms != nil {
		links = append(links, fmt.Sprintf(`<%s/llms.txt>; rel="llms-txt"; type="text/plain"`, base))
	}
	if ds.agentReady.card != nil {
		links = append(links, fmt.Sprintf(`<%s/.well-known/agent-card.json>; rel="agent-card"; type="application/json"`, base))
	}
	return links
}

func (ds *UIHost) markdownAlternateLink(ctx context.Context, req *http.Request, base string) string {
	if !ds.pageDocsOn() || routeMetaOff(ctx) {
		return ""
	}
	scr, _, ok := ds.App.Router.Resolve(routePath(req))
	if !ok || scr.NoLLMMD {
		return ""
	}
	return fmt.Sprintf(`<%s%s>; rel="alternate"; type="text/markdown"`, base+i18n.PathPrefix(ctx), markdownAlternate(req.URL.EscapedPath()))
}

func (ds *UIHost) writeAgentLinkHeaders(ctx context.Context, w http.ResponseWriter, req *http.Request) {
	if ds.agentReady == nil || !ds.agentReady.linkHeaders {
		return
	}
	base := ds.resolveBaseURL(req)
	if hasDisallowedLinkChar(base) {
		return
	}
	links := ds.coreAgentLinks(base)
	catPath, ardPath := ds.getARDManifestPaths()
	links = appendSafeLink(links, base, catPath, `<%s>; rel="ai-catalog"; type="application/ai-catalog+json"`)
	links = appendSafeLink(links, base, ardPath, `<%s>; rel="ard"; type="application/ai-catalog+json"`)
	links = appendSafeLink(links, base, ds.getRSLPath(), `<%s>; rel="license"; type="application/rsl+xml"`)
	if ds.agentReady.card != nil {
		links = appendSafeLink(links, base, ds.agentReady.card.MCPEndpoint, `<%s>; rel="service"`)
	}
	links = appendSafeLink(links, base, ds.agentReady.openAPI, `<%s>; rel="service-desc"; type="application/json"`)
	if alt := ds.markdownAlternateLink(ctx, req, base); alt != "" {
		links = append(links, alt)
	}
	ds.addLinks(w, links)
}

func (ds *UIHost) addLinks(w http.ResponseWriter, links []string) {
	if len(links) == 0 {
		return
	}
	if !ds.baseURLPinned() {
		w.Header().Add("Vary", "Host")
		w.Header().Add("Vary", "X-Forwarded-Proto")
	}
	prev := w.Header().Get("Link")
	joined := strings.Join(links, ", ")
	if prev != "" {
		joined = prev + ", " + joined
	}
	w.Header().Set("Link", joined)
}

func markdownAlternate(path string) string {
	var b strings.Builder
	b.Grow(len(path))
	for i := range len(path) {
		if c := path[i]; (c >= 0x20 && c != 0x7f) || c == '\t' {
			b.WriteByte(c)
		}
	}
	path = b.String()
	if path == "" || path == "/" {
		return "/llm.md"
	}
	return strings.TrimRight(path, "/") + "/llm.md"
}

func (ds *UIHost) pageDocsOn() bool {
	return ds.App != nil && ds.llmMDPublic && !ds.App.NoLLMMD
}

func setPageMarkdownHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Add("Vary", "Cookie")
}

func (ds *UIHost) serveMarkdownForPage(w http.ResponseWriter, r *http.Request) bool {
	if !ds.pageDocsOn() {
		return false
	}
	screen, _, ok := ds.App.Router.Resolve(routePath(r))
	if !ok || screen.NoLLMMD {
		return false
	}
	ctx, recorded := app.TrackStatus(ds.pageCtx(w, r, routePath(r)))
	res, ok := app.ScreenLLMMDForPath(ctx, ds.App, routePath(r))
	if res.Err != nil {
		setPageMarkdownHeaders(w)
		ds.servePageFailure(w, r, routePath(r), res.Err)
		return true
	}
	if !ok {
		return false
	}
	status := DocStatus(res.Component, recorded())
	switch res.Decision.Kind {
	case app.DecisionRedirect:
		w.Header().Add("Vary", "Accept")
		http.Redirect(w, r, scrubCtl(escapeRedirectLocation(res.Decision.URL)), http.StatusSeeOther)
		return true
	case app.DecisionBlock:
		status = res.Decision.Status
		if status < 400 || status > 599 {
			status = http.StatusInternalServerError
		}
	}
	md := ds.LLMMDWithSEO(ctx, routePath(r), screen, res)
	w.Header().Add("Vary", "Accept")
	setPageMarkdownHeaders(w)
	if status != 0 {
		w.WriteHeader(status)
	}
	w.Write([]byte(md))
	return true
}
