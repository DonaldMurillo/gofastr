package uiaudit

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// IntrospectionOptions configures how GoFastr app metadata and routes are discovered.
type IntrospectionOptions struct {
	BaseURL    string
	ProjectDir string
	MCPURL     string
	MCPKey     string
	AsUser     string
	Pages      []string
	Client     *http.Client
}

// DiscoveryResult holds grounded routes, entity schemas, and optional dev auth cookie.
type DiscoveryResult struct {
	Source  string
	Pages   []PageContext
	Cookie  *devstate.Session
	BaseURL string
}

// DiscoverApp discovers routes and schemas via MCP introspection with fallback to sitemap.xml and "/".
func DiscoverApp(ctx context.Context, opts IntrospectionOptions) (DiscoveryResult, error) {
	baseURL, mcpURL, mcpKey := resolveDiscoveryEndpoint(opts)
	if baseURL == "" {
		return DiscoveryResult{}, errors.New("audit ui: --url or a running --dir project is required")
	}

	httpClient := wrapClientRejectCrossOriginRedirects(opts.Client, 8*time.Second)

	res := DiscoveryResult{BaseURL: baseURL}
	mcpPages, err := discoverMCPMetadata(ctx, httpClient, mcpURL, mcpKey, opts.AsUser, &res)
	if err != nil {
		return DiscoveryResult{}, err
	}

	if len(opts.Pages) > 0 {
		res.Source = "explicit"
		res.Pages = buildExplicitPages(opts.Pages, mcpPages)
		return res, nil
	}
	if len(mcpPages) > 0 {
		res.Source = "mcp_introspection"
		res.Pages = mcpPages
		return res, nil
	}

	res.Source = "sitemap"
	res.Pages = discoverSitemapPages(ctx, httpClient, baseURL)
	return res, nil
}

func resolveDiscoveryEndpoint(opts IntrospectionOptions) (baseURL, mcpURL, mcpKey string) {
	baseURL = strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	mcpKey = opts.MCPKey
	var devBase, devDir string
	var appPID int
	if opts.ProjectDir != "" {
		devDir = devstate.Dir(opts.ProjectDir)
		if st, err := devstate.Read(devDir); err == nil {
			if st.Addr != "" {
				devBase = strings.TrimRight(devstate.URL(st.Addr), "/")
			}
			appPID = st.AppPID
		}
	}
	if baseURL == "" && devBase != "" {
		baseURL = devBase
	}
	if baseURL != "" {
		mcpURL = nonEmpty(strings.TrimSpace(opts.MCPURL), baseURL+"/mcp")
	}
	if mcpKey == "" && appPID > 0 && devBase != "" && sameOriginStr(baseURL, devBase) && sameOriginStr(mcpURL, devBase) {
		mcpKey = devstate.Proof(devDir, appPID)
	}
	return baseURL, mcpURL, mcpKey
}

func wrapClientRejectCrossOriginRedirects(base *http.Client, timeout time.Duration) *http.Client {
	cp := http.Client{Timeout: timeout}
	if base != nil {
		cp = *base
	}
	origCheck := cp.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 0 && !sameURLOrigin(via[0].URL, req.URL) {
			return fmt.Errorf("refused cross-origin redirect from %s to %s", via[0].URL.Host, req.URL.Host)
		}
		if origCheck != nil {
			return origCheck(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &cp
}

func sameOriginStr(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil {
		return false
	}
	return sameURLOrigin(ua, ub)
}

func sameURLOrigin(a, b *url.URL) bool {
	if a == nil || b == nil || a.Scheme == "" || b.Scheme == "" || a.Host == "" || b.Host == "" {
		return false
	}
	sa, sb := asciicase.Lower(a.Scheme), asciicase.Lower(b.Scheme)
	if sa != sb {
		return false
	}
	return asciicase.EqualFold(a.Hostname(), b.Hostname()) && effectivePort(sa, a.Port()) == effectivePort(sb, b.Port())
}

func effectivePort(scheme, port string) string {
	if port != "" {
		return port
	}
	switch scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

func discoverMCPMetadata(ctx context.Context, client *http.Client, mcpURL, mcpKey, asUser string, res *DiscoveryResult) ([]PageContext, error) {
	entities, _ := fetchMCPEntities(ctx, client, mcpURL, mcpKey)
	mcpPages, _ := fetchMCPPages(ctx, client, mcpURL, mcpKey, entities)
	if asUser != "" {
		if mcpKey == "" {
			return nil, fmt.Errorf("audit ui: --as %q requires a dev MCP key matching the target app", asUser)
		}
		sess, err := mintDevSession(ctx, client, mcpURL, mcpKey, asUser)
		if err != nil {
			return nil, fmt.Errorf("audit ui: establish session for %q: %w", asUser, err)
		}
		res.Cookie = sess
	}
	return mcpPages, nil
}

func buildExplicitPages(paths []string, mcpPages []PageContext) []PageContext {
	byPath := make(map[string]PageContext, len(mcpPages))
	for _, p := range mcpPages {
		byPath[p.Path] = p
	}
	out := make([]PageContext, 0, len(paths))
	for _, p := range paths {
		norm := normalizeRoutePath(p)
		if existing, ok := byPath[norm]; ok {
			out = append(out, existing)
			continue
		}
		if existing, ok := byPath[routePathOnly(norm)]; ok {
			existing.Path = norm
			out = append(out, existing)
			continue
		}
		out = append(out, PageContext{
			Path:     norm,
			PageKind: inferPageKind(norm, "", nil),
		})
	}
	return out
}

func discoverSitemapPages(ctx context.Context, client *http.Client, baseURL string) []PageContext {
	sitemapPages, err := fetchSitemapPages(ctx, client, baseURL)
	if err != nil {
		return []PageContext{{Path: "/", PageKind: "custom"}}
	}
	out := make([]PageContext, 0, len(sitemapPages))
	for _, p := range sitemapPages {
		out = append(out, PageContext{
			Path:     p,
			PageKind: inferPageKind(p, "", nil),
		})
	}
	return out
}

func callMCPTool(ctx context.Context, client *http.Client, mcpURL, devKey, tool string, args map[string]any) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}
	reqBody, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      tool,
			"arguments": args,
		},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if devKey != "" {
		req.Header.Set(devstate.KeyHeader, devKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mcp %s status %d", tool, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	return decodeMCPRPCResponse(tool, body)
}

func decodeMCPRPCResponse(tool string, body []byte) (map[string]any, error) {
	var rpc struct {
		Result struct {
			StructuredContent map[string]any `json:"structuredContent"`
			Content           []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := jsonexact.Unmarshal(body, &rpc); err != nil {
		return nil, err
	}
	if rpc.Error != nil {
		return nil, errors.New(rpc.Error.Message)
	}
	if rpc.Result.IsError {
		return nil, fmt.Errorf("mcp tool %s returned error", tool)
	}
	if rpc.Result.StructuredContent != nil {
		return rpc.Result.StructuredContent, nil
	}
	for _, c := range rpc.Result.Content {
		if c.Type != "text" || !strings.HasPrefix(strings.TrimSpace(c.Text), "{") {
			continue
		}
		var parsed map[string]any
		if err := jsonexact.Unmarshal([]byte(c.Text), &parsed); err == nil {
			return parsed, nil
		}
	}
	return nil, fmt.Errorf("mcp tool %s returned no structured content", tool)
}

func fetchMCPPages(ctx context.Context, client *http.Client, mcpURL, devKey string, entities map[string][]FieldSchema) ([]PageContext, error) {
	data, err := callMCPTool(ctx, client, mcpURL, devKey, "app_pages", nil)
	if err != nil {
		return nil, err
	}
	rawPages, ok := data["pages"].([]any)
	if !ok {
		return nil, fmt.Errorf("app_pages missing pages list")
	}
	var out []PageContext
	seen := map[string]bool{}
	for _, item := range rawPages {
		if pageCtx, ok := parseMCPPageItem(item, seen, entities); ok {
			out = append(out, pageCtx)
		}
	}
	return out, nil
}

func parseMCPPageItem(item any, seen map[string]bool, entities map[string][]FieldSchema) (PageContext, bool) {
	m, ok := item.(map[string]any)
	if !ok {
		return PageContext{}, false
	}
	p, _ := m["path"].(string)
	if p == "" || strings.Contains(p, "{") || strings.Contains(p, ":") {
		return PageContext{}, false
	}
	if redir, _ := m["redirect_to"].(string); redir != "" {
		return PageContext{}, false
	}
	p = normalizeRoutePath(p)
	if seen[p] {
		return PageContext{}, false
	}
	seen[p] = true
	title, _ := m["title"].(string)
	src, _ := m["source"].(string)
	policies, _ := m["policies"].(float64)
	layouts := extractStringSlice(m["layouts"])
	entName, schema := matchEntityForRoute(p, entities)
	return PageContext{
		Path:       p,
		Title:      title,
		PageKind:   inferPageKind(p, title, layouts),
		EntityName: entName,
		SourceFile: src,
		AuthScoped: policies > 0,
		Schema:     schema,
		Layouts:    layouts,
	}, true
}

func extractStringSlice(raw any) []string {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func fetchMCPEntities(ctx context.Context, client *http.Client, mcpURL, devKey string) (map[string][]FieldSchema, error) {
	data, err := callMCPTool(ctx, client, mcpURL, devKey, "app_entities", nil)
	if err != nil {
		return nil, err
	}
	raw, present := data["entities"]
	if !present || raw == nil {
		return nil, nil
	}
	rawEntities, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("app_entities returned unexpected entities type %T", raw)
	}
	out := make(map[string][]FieldSchema)
	for _, item := range rawEntities {
		fetchMCPEntityDetail(ctx, client, mcpURL, devKey, item, out)
	}
	return out, nil
}

func fetchMCPEntityDetail(ctx context.Context, client *http.Client, mcpURL, devKey string, item any, out map[string][]FieldSchema) {
	m, ok := item.(map[string]any)
	if !ok {
		return
	}
	name, _ := m["name"].(string)
	if name == "" {
		return
	}
	detail, err := callMCPTool(ctx, client, mcpURL, devKey, "app_entities", map[string]any{"name": name})
	if err != nil {
		out[strings.ToLower(name)] = nil
		return
	}
	out[strings.ToLower(name)] = parseMCPFieldSchemas(detail["fields"])
}

func parseMCPFieldSchemas(raw any) []FieldSchema {
	rawFields, ok := raw.([]any)
	if !ok {
		return nil
	}
	var fields []FieldSchema
	for _, rf := range rawFields {
		fm, ok := rf.(map[string]any)
		if !ok {
			continue
		}
		fn, _ := fm["name"].(string)
		if fn == "" {
			continue
		}
		ft, _ := fm["type"].(string)
		req, _ := fm["required"].(bool)
		fields = append(fields, FieldSchema{Name: fn, Type: ft, Required: req})
	}
	return fields
}

func mintDevSession(ctx context.Context, client *http.Client, mcpURL, devKey, asUser string) (*devstate.Session, error) {
	data, err := callMCPTool(ctx, client, mcpURL, devKey, devstate.SessionTool, map[string]any{"as": asUser})
	if err != nil {
		return nil, err
	}
	name, _ := data["name"].(string)
	val, _ := data["value"].(string)
	sec, _ := data["secure"].(bool)
	if name == "" || val == "" {
		return nil, fmt.Errorf("dev_session returned no cookie")
	}
	return &devstate.Session{Name: name, Value: val, Secure: sec}, nil
}

func matchEntityForRoute(path string, entities map[string][]FieldSchema) (string, []FieldSchema) {
	if len(entities) == 0 {
		return "", nil
	}
	lower := strings.ToLower(routePathOnly(path))
	names := make([]string, 0, len(entities))
	for name := range entities {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if len(names[i]) != len(names[j]) {
			return len(names[i]) > len(names[j])
		}
		return names[i] < names[j]
	})
	for _, name := range names {
		if strings.Contains(lower, "/"+name) || strings.Contains(lower, "/"+name+"s") {
			return name, entities[name]
		}
	}
	return "", nil
}

func inferPageKind(path, title string, layouts []string) string {
	lpath := strings.ToLower(routePathOnly(path))
	ltitle := strings.ToLower(title)
	for _, l := range layouts {
		ll := strings.ToLower(l)
		if strings.Contains(ll, "admin") || strings.Contains(ll, "dashboard") || strings.Contains(ll, "app") || strings.Contains(ll, "sidebar") {
			if strings.Contains(lpath, "/new") || strings.Contains(lpath, "/create") || strings.Contains(lpath, "/edit") || strings.Contains(lpath, "/settings") {
				return "form"
			}
			return "dashboard"
		}
	}
	switch {
	case strings.Contains(lpath, "/login") || strings.Contains(lpath, "/signup") || strings.Contains(lpath, "/register") ||
		strings.Contains(lpath, "/new") || strings.Contains(lpath, "/create") || strings.Contains(lpath, "/settings"):
		return "form"
	case strings.Contains(lpath, "/admin") || strings.Contains(lpath, "/dashboard") || strings.Contains(ltitle, "dashboard"):
		return "dashboard"
	case strings.Contains(lpath, "/docs") || strings.Contains(lpath, "/guide") || strings.Contains(lpath, "/components"):
		return "docs"
	case strings.Contains(lpath, "/customers") || strings.Contains(lpath, "/invoices") || strings.Contains(lpath, "/orders") ||
		strings.Contains(lpath, "/users") || strings.Contains(lpath, "/items") || strings.Contains(lpath, "/subscriptions") ||
		strings.Contains(lpath, "/webhooks"):
		return "entity_list"
	default:
		return "custom"
	}
}

func routePathOnly(p string) string {
	path, _, _ := strings.Cut(normalizeRoutePath(p), "?")
	return path
}

func normalizeRoutePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if u, err := url.Parse(p); err == nil && (u.Path != "" || u.RawQuery != "") {
		path := u.Path
		if path == "" {
			path = "/"
		}
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		if u.RawQuery != "" {
			return path + "?" + u.RawQuery
		}
		return path
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func fetchSitemapPages(ctx context.Context, client *http.Client, baseURL string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/sitemap.xml", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sitemap status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Pages []string `xml:"url>loc"`
	}
	if err := xml.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	if len(doc.Pages) == 0 {
		return []string{"/"}, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, loc := range doc.Pages {
		p := normalizeRoutePath(loc)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}
