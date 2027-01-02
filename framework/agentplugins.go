package framework

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// Agent Plugins 1.1.0 canonical schema identifiers and default routes
// (https://agent-plugins.org/specification).
const (
	AgentPluginSchemaURL    = "https://agent-plugins.org/schemas/1.1.0/plugin.schema.json"
	AgentPluginMCPSchemaURL = "https://agent-plugins.org/schemas/1.1.0/mcp.schema.json"
	AgentPluginManifestPath = "/plugin.json"
	AgentPluginMCPPath      = "/mcp.json"
)

const maxAgentPluginArchiveCacheEntries = 16

type cachedAgentPluginArchive struct {
	raw    []byte
	digest string
}

type agentPluginArchiveCache struct {
	mu      sync.Mutex
	entries map[string]cachedAgentPluginArchive
}

// AgentPluginConfig configures portable Agent Plugins 1.1.0 publishing:
// GET /plugin.json, GET /mcp.json (when MCP servers are present), and a
// deterministic ZIP bundle at ArchivePath (default
// "/.well-known/agent-plugins/<Name>.zip", media type application/agent-plugins+zip).
type AgentPluginConfig struct {
	// Name is the required portable plugin name (1-64 chars, [a-z0-9.-],
	// starting with [a-z0-9], not ending with '.' or '-', no '--' or '..').
	Name string
	// DisplayName is an optional human-readable presentation name.
	DisplayName string
	// Version is an optional semantic version string.
	Version string
	// Description summarizes the plugin.
	Description string
	// Author describes the plugin author.
	Author *AgentPluginAuthor
	// Homepage is an optional project homepage URL (root-relative or http(s)).
	Homepage string
	// Repository is an optional source repository URL.
	Repository string
	// License is an optional SPDX license identifier or expression (e.g. "MIT").
	License string
	// PrivacyPolicyURL is an optional privacy policy URL.
	PrivacyPolicyURL string
	// TermsOfServiceURL is an optional terms of service URL.
	TermsOfServiceURL string
	// Keywords are optional discovery keywords.
	Keywords []string
	// Extensions carries optional reverse-domain namespaced extension objects.
	Extensions map[string]map[string]any
	// Skills are embedded in the ZIP bundle under skills/<Name>/SKILL.md.
	Skills []AgentPluginSkill
	// MCPServers maps server names to portable Agent Plugins mcp.json entries.
	// When empty and WithMCP() is active (unless DisableAutoMCP is true), a
	// default streamable-http entry pointing to <base>/mcp is emitted.
	MCPServers map[string]AgentPluginMCPServer
	// DisableAutoMCP suppresses the automatic streamable-http MCP entry when
	// MCPServers is empty.
	DisableAutoMCP bool
	// ArchivePath overrides the ZIP bundle route (defaults to
	// "/.well-known/agent-plugins/<Name>.zip").
	ArchivePath string
}

// AgentPluginAuthor identifies the author of an Agent Plugin.
type AgentPluginAuthor struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	URL   string `json:"url,omitempty"`
}

// AgentPluginSkill is one Agent Skill packaged under skills/<Name>/SKILL.md.
type AgentPluginSkill struct {
	Name    string // directory name under skills/ (same naming constraints as plugin Name)
	Content string // full SKILL.md markdown content with YAML frontmatter
}

// AgentPluginMCPServer is one server entry in mcp.json (Agent Plugins §7.2).
type AgentPluginMCPServer struct {
	Type       string            `json:"type"` // "streamable-http", "sse", or "stdio"
	URL        string            `json:"url,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Command    string            `json:"command,omitempty"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Cwd        string            `json:"cwd,omitempty"`
	Extensions map[string]any    `json:"extensions,omitempty"`
}

// WithAgentPlugin publishes a portable Agent Plugins 1.1.0 package:
// /plugin.json, /mcp.json (when MCP servers are configured or derived from
// WithMCP), and a deterministic ZIP archive at /.well-known/agent-plugins/<name>.zip.
// Invalid configurations panic at option construction time.
func WithAgentPlugin(cfg AgentPluginConfig) AppOption {
	cloned := cloneAgentPluginConfig(cfg)
	validateAgentPluginConfig(&cloned)
	return func(a *App) { a.agentPlugin = &cloned }
}

func (c *AgentPluginConfig) archivePath() string {
	if c.ArchivePath != "" {
		return c.ArchivePath
	}
	return "/.well-known/agent-plugins/" + c.Name + ".zip"
}

func cloneAgentPluginConfig(cfg AgentPluginConfig) AgentPluginConfig {
	out := cfg
	out.Name = strings.TrimSpace(cfg.Name)
	out.ArchivePath = strings.TrimSpace(cfg.ArchivePath)
	if cfg.Author != nil {
		au := *cfg.Author
		out.Author = &au
	}
	out.Keywords = slices.Clone(cfg.Keywords)
	if cfg.Extensions != nil {
		out.Extensions = make(map[string]map[string]any, len(cfg.Extensions))
		for k, v := range cfg.Extensions {
			out.Extensions[k] = deepCloneJSONMap(v)
		}
	}
	out.Skills = slices.Clone(cfg.Skills)
	if cfg.MCPServers != nil {
		out.MCPServers = make(map[string]AgentPluginMCPServer, len(cfg.MCPServers))
		for k, s := range cfg.MCPServers {
			s.Headers = maps.Clone(s.Headers)
			s.Args = slices.Clone(s.Args)
			s.Env = maps.Clone(s.Env)
			s.Extensions = deepCloneJSONMap(s.Extensions)
			out.MCPServers[k] = s
		}
	}
	return out
}

func isValidHTTPHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isDigit := c >= '0' && c <= '9'
		isTokenPunct := strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c))
		if !isAlpha && !isDigit && !isTokenPunct {
			return false
		}
	}
	return true
}

func isValidHTTPHeaderValue(val string) bool {
	for i := 0; i < len(val); i++ {
		c := val[i]
		if c == '\r' || c == '\n' || c == 0x00 || (c < 0x20 && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}

func hasUnsafeRelPathPart(rel string) bool {
	if strings.ContainsRune(rel, '\\') {
		return true
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func hasControlBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isValidAgentPluginCwd(cwd string) bool {
	if hasControlBytes(cwd) {
		return false
	}
	for _, root := range []string{"${PLUGIN_ROOT}", "${PLUGIN_DATA}"} {
		if cwd == root {
			return true
		}
		if rel, ok := strings.CutPrefix(cwd, root+"/"); ok {
			return !hasUnsafeRelPathPart(rel)
		}
	}
	if rel, ok := strings.CutPrefix(cwd, "./"); ok {
		return !hasUnsafeRelPathPart(rel)
	}
	return false
}

func isValidAgentPluginCommand(cmd string) bool {
	if strings.TrimSpace(cmd) == "" || hasControlBytes(cmd) || strings.ContainsRune(cmd, '\\') {
		return false
	}
	if rel, ok := strings.CutPrefix(cmd, "./"); ok {
		return strings.TrimSpace(rel) != "" && !hasUnsafeRelPathPart(rel)
	}
	if strings.ContainsRune(cmd, '/') || cmd == "." || cmd == ".." {
		return false
	}
	if len(cmd) >= 2 && ((cmd[0] >= 'A' && cmd[0] <= 'Z') || (cmd[0] >= 'a' && cmd[0] <= 'z')) && cmd[1] == ':' {
		return false
	}
	return true
}

func validateAgentPluginRemoteURL(field, raw string) {
	validateWellKnownURL("framework.WithAgentPlugin", field, raw)
	if strings.Contains(raw, "#") {
		panic("framework.WithAgentPlugin: " + field + " must not contain a fragment")
	}
	if strings.HasPrefix(raw, "/") {
		return
	}
	u, err := url.Parse(raw)
	if err != nil {
		panic("framework.WithAgentPlugin: " + field + " must be a valid URL")
	}
	if u.User != nil || u.Fragment != "" {
		panic("framework.WithAgentPlugin: " + field + " must not contain userinfo or fragment")
	}
	if strings.EqualFold(u.Scheme, "http") && !isLoopbackHost(u.Hostname()) {
		panic("framework.WithAgentPlugin: " + field + " must use https for non-loopback hosts")
	}
}

func validateAgentPluginConfig(cfg *AgentPluginConfig) {
	if !isValidAgentPluginName(cfg.Name) {
		panic(fmt.Sprintf("framework.WithAgentPlugin: invalid Name %q (1-64 chars, [a-z0-9.-], start with [a-z0-9], no trailing '.'/'-', no '--' or '..')", cfg.Name))
	}
	validateAgentPluginURLs(cfg)
	validateWellKnownRoutePath("framework.WithAgentPlugin", "ArchivePath", cfg.ArchivePath)
	validateAgentPluginExtensions(cfg.Extensions)
	validateAgentPluginSkills(cfg.Skills)
	for _, name := range slices.Sorted(maps.Keys(cfg.MCPServers)) {
		validateAgentPluginMCPServer(name, cfg.MCPServers[name])
	}
}

func validateAgentPluginURLs(cfg *AgentPluginConfig) {
	for _, f := range [][2]string{
		{"Homepage", cfg.Homepage},
		{"Repository", cfg.Repository},
		{"PrivacyPolicyURL", cfg.PrivacyPolicyURL},
		{"TermsOfServiceURL", cfg.TermsOfServiceURL},
	} {
		validateWellKnownURL("framework.WithAgentPlugin", f[0], f[1])
	}
	if cfg.Author != nil && cfg.Author.URL != "" {
		validateWellKnownURL("framework.WithAgentPlugin", "Author.URL", cfg.Author.URL)
	}
}

func validateAgentPluginExtensions(exts map[string]map[string]any) {
	for _, ns := range slices.Sorted(maps.Keys(exts)) {
		ext := exts[ns]
		if strings.TrimSpace(ns) == "" {
			panic("framework.WithAgentPlugin: Extensions namespace cannot be empty")
		}
		if ext == nil {
			panic(fmt.Sprintf("framework.WithAgentPlugin: Extensions[%q] must be a non-nil JSON object", ns))
		}
		validateJCSValue(fmt.Sprintf("framework.WithAgentPlugin: Extensions[%q]", ns), ext)
	}
}

func validateAgentPluginSkills(skills []AgentPluginSkill) {
	seenSkill := map[string]bool{}
	for i, sk := range skills {
		if !isValidAgentPluginName(sk.Name) {
			panic(fmt.Sprintf("framework.WithAgentPlugin: Skills[%d].Name %q is invalid", i, sk.Name))
		}
		if seenSkill[sk.Name] {
			panic(fmt.Sprintf("framework.WithAgentPlugin: duplicate skill %q", sk.Name))
		}
		if strings.TrimSpace(sk.Content) == "" {
			panic(fmt.Sprintf("framework.WithAgentPlugin: Skills[%d] (%s): Content is required", i, sk.Name))
		}
		seenSkill[sk.Name] = true
	}
}

func validateAgentPluginMCPServer(name string, srv AgentPluginMCPServer) {
	if strings.TrimSpace(name) == "" {
		panic("framework.WithAgentPlugin: MCPServers key cannot be empty")
	}
	validateAgentPluginMCPExtensions(name, srv.Extensions)
	switch srv.Type {
	case "streamable-http", "sse":
		validateAgentPluginRemoteMCP(name, srv)
	case "stdio":
		validateAgentPluginStdioMCP(name, srv)
	default:
		panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q]: Type must be streamable-http, sse, or stdio", name))
	}
}

func validateAgentPluginMCPExtensions(name string, exts map[string]any) {
	if len(exts) == 0 {
		return
	}
	for _, extNS := range slices.Sorted(maps.Keys(exts)) {
		if strings.TrimSpace(extNS) == "" {
			panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q].Extensions namespace cannot be empty", name))
		}
		if _, ok := exts[extNS].(map[string]any); !ok {
			panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q].Extensions[%q] must be a JSON object", name, extNS))
		}
	}
	validateJCSValue(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q].Extensions", name), exts)
}

func validateAgentPluginRemoteMCP(name string, srv AgentPluginMCPServer) {
	if strings.TrimSpace(srv.URL) == "" {
		panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q]: URL is required for type %q", name, srv.Type))
	}
	validateAgentPluginRemoteURL("MCPServers."+name+".URL", srv.URL)
	validateAgentPluginHeaders(name, srv.Headers)
	if srv.Command != "" || len(srv.Args) > 0 || len(srv.Env) > 0 || srv.Cwd != "" {
		panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q]: stdio fields not permitted on type %q", name, srv.Type))
	}
}

func validateAgentPluginHeaders(name string, headers map[string]string) {
	seenHeaders := map[string]bool{}
	for _, hk := range slices.Sorted(maps.Keys(headers)) {
		if !isValidHTTPHeaderName(hk) {
			panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q].Headers[%q]: invalid HTTP header name", name, hk))
		}
		lower := asciicase.Lower(hk)
		if seenHeaders[lower] {
			panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q].Headers: case-insensitive duplicate header %q", name, hk))
		}
		seenHeaders[lower] = true
		if !isValidHTTPHeaderValue(headers[hk]) {
			panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q].Headers[%q]: invalid HTTP header value", name, hk))
		}
	}
}

func validateAgentPluginStdioMCP(name string, srv AgentPluginMCPServer) {
	if !isValidAgentPluginCommand(srv.Command) {
		panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q]: Command must be a bare executable name or plugin-relative './' path without '..' segments or control bytes", name))
	}
	if srv.URL != "" || len(srv.Headers) > 0 {
		panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q]: URL/Headers not permitted on stdio", name))
	}
	if srv.Cwd != "" && !isValidAgentPluginCwd(srv.Cwd) {
		panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q]: Cwd must start with './', '${PLUGIN_ROOT}', or '${PLUGIN_DATA}' without '..' segments or control bytes", name))
	}
	for _, envKey := range slices.Sorted(maps.Keys(srv.Env)) {
		if strings.EqualFold(envKey, "PLUGIN_ROOT") || strings.EqualFold(envKey, "PLUGIN_DATA") {
			panic(fmt.Sprintf("framework.WithAgentPlugin: MCPServers[%q]: Env must not override %s", name, envKey))
		}
	}
}

func isLowerAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func isValidAgentPluginName(s string) bool {
	if len(s) < 1 || len(s) > 64 || !isLowerAlnum(s[0]) {
		return false
	}
	last := s[len(s)-1]
	if last == '.' || last == '-' || strings.Contains(s, "--") || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !isLowerAlnum(c) && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

func (a *App) mountAgentPlugin() {
	if a.agentPlugin == nil || a.agentPluginMounted {
		return
	}
	a.agentPluginMounted = true
	a.router.Get(AgentPluginManifestPath, http.HandlerFunc(a.handleAgentPluginManifest))
	if a.hasAgentPluginMCP() {
		a.router.Get(AgentPluginMCPPath, http.HandlerFunc(a.handleAgentPluginMCP))
	}
	a.router.Get(a.agentPlugin.archivePath(), http.HandlerFunc(a.handleAgentPluginArchive))
}

func (a *App) hasAgentPluginMCP() bool {
	if a.agentPlugin == nil {
		return false
	}
	return len(a.agentPlugin.MCPServers) > 0 || (a.mcpAutoMount && !a.mcpMountDevImplied && !a.agentPlugin.DisableAutoMCP)
}

func (a *App) buildAgentPluginManifest(base string) map[string]any {
	cfg := a.agentPlugin
	doc := map[string]any{
		"$schema": AgentPluginSchemaURL,
		"name":    cfg.Name,
	}
	if cfg.DisplayName != "" {
		doc["displayName"] = cfg.DisplayName
	}
	if cfg.Version != "" {
		doc["version"] = cfg.Version
	}
	if cfg.Description != "" {
		doc["description"] = cfg.Description
	}
	if cfg.Author != nil && (cfg.Author.Name != "" || cfg.Author.Email != "" || cfg.Author.URL != "") {
		au := *cfg.Author
		if au.URL != "" {
			au.URL = resolveCatalogURL(base, au.URL)
		}
		doc["author"] = au
	}
	if cfg.Homepage != "" {
		doc["homepage"] = resolveCatalogURL(base, cfg.Homepage)
	}
	if cfg.Repository != "" {
		doc["repository"] = resolveCatalogURL(base, cfg.Repository)
	}
	if cfg.License != "" {
		doc["license"] = cfg.License
	}
	if cfg.PrivacyPolicyURL != "" {
		doc["privacyPolicyUrl"] = resolveCatalogURL(base, cfg.PrivacyPolicyURL)
	}
	if cfg.TermsOfServiceURL != "" {
		doc["termsOfServiceUrl"] = resolveCatalogURL(base, cfg.TermsOfServiceURL)
	}
	if len(cfg.Keywords) > 0 {
		doc["keywords"] = cfg.Keywords
	}
	if len(cfg.Extensions) > 0 {
		doc["extensions"] = cfg.Extensions
	}
	return doc
}

func (a *App) buildAgentPluginMCP(base string) map[string]any {
	cfg := a.agentPlugin
	servers := make(map[string]AgentPluginMCPServer, max(1, len(cfg.MCPServers)))
	if len(cfg.MCPServers) > 0 {
		for k, srv := range cfg.MCPServers {
			if srv.URL != "" {
				srv.URL = resolveCatalogURL(base, srv.URL)
			}
			servers[k] = srv
		}
	} else if a.mcpAutoMount && !a.mcpMountDevImplied && !cfg.DisableAutoMCP {
		servers[cfg.Name] = AgentPluginMCPServer{
			Type: "streamable-http",
			URL:  base + "/mcp",
		}
	}
	return map[string]any{
		"$schema":    AgentPluginMCPSchemaURL,
		"mcpServers": servers,
	}
}

func (a *App) agentPluginArchive(base string) ([]byte, string, error) {
	a.agentPluginCache.mu.Lock()
	if cached, ok := a.agentPluginCache.entries[base]; ok {
		a.agentPluginCache.mu.Unlock()
		return cached.raw, cached.digest, nil
	}
	a.agentPluginCache.mu.Unlock()

	manifestBytes, err := json.MarshalIndent(a.buildAgentPluginManifest(base), "", "  ")
	if err != nil {
		return nil, "", err
	}
	manifestBytes = append(manifestBytes, '\n')

	type zipEntry struct {
		name string
		data []byte
	}
	entries := []zipEntry{{name: "plugin.json", data: manifestBytes}}
	if a.hasAgentPluginMCP() {
		mcpBytes, err := json.MarshalIndent(a.buildAgentPluginMCP(base), "", "  ")
		if err != nil {
			return nil, "", err
		}
		entries = append(entries, zipEntry{name: "mcp.json", data: append(mcpBytes, '\n')})
	}
	skills := slices.Clone(a.agentPlugin.Skills)
	slices.SortFunc(skills, func(x, y AgentPluginSkill) int { return strings.Compare(x.Name, y.Name) })
	for _, sk := range skills {
		entries = append(entries, zipEntry{
			name: "skills/" + sk.Name + "/SKILL.md",
			data: []byte(sk.Content),
		})
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fixedTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:     e.name,
			Method:   zip.Deflate,
			Modified: fixedTime,
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return nil, "", err
		}
		if _, err := w.Write(e.data); err != nil {
			return nil, "", err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, "", err
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	digest := fmt.Sprintf("sha256:%x", sum)

	a.agentPluginCache.mu.Lock()
	if a.agentPluginCache.entries == nil {
		a.agentPluginCache.entries = make(map[string]cachedAgentPluginArchive, 2)
	}
	if len(a.agentPluginCache.entries) >= maxAgentPluginArchiveCacheEntries {
		clear(a.agentPluginCache.entries)
	}
	a.agentPluginCache.entries[base] = cachedAgentPluginArchive{raw: raw, digest: digest}
	a.agentPluginCache.mu.Unlock()

	return raw, digest, nil
}

func (a *App) handleAgentPluginManifest(w http.ResponseWriter, r *http.Request) {
	if a.agentPlugin == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	a.writeWellKnownJSON(w, r, a.buildAgentPluginManifest(a.resolveWellKnownBase(r)))
}

func (a *App) handleAgentPluginMCP(w http.ResponseWriter, r *http.Request) {
	if a.agentPlugin == nil || !a.hasAgentPluginMCP() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	a.writeWellKnownJSON(w, r, a.buildAgentPluginMCP(a.resolveWellKnownBase(r)))
}

func (a *App) handleAgentPluginArchive(w http.ResponseWriter, r *http.Request) {
	if a.agentPlugin == nil {
		http.NotFound(w, r)
		return
	}
	raw, _, err := a.agentPluginArchive(a.resolveWellKnownBase(r))
	if err != nil {
		slog.Warn("agent-plugin: build archive", "error", err)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	a.varyWellKnown(w)
	w.Header().Set("Content-Type", ARDTypeAgentPluginsZip)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(raw)
}
