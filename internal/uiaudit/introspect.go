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
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

// IntrospectionOptions configures how GoFastr app metadata and routes are discovered.
type IntrospectionOptions struct {
	BaseURL    string
	ProjectDir string   // optional: reads .gofastr/dev for dev MCP key & addr
	MCPURL     string   // optional: explicit /mcp endpoint override
	MCPKey     string   // optional: explicit X-Gofastr-Dev-Key override
	AsUser     string   // optional: email or id to mint a dev_session cookie
	Pages      []string // optional: explicit route override
	Client     *http.Client
}

// DiscoveryResult holds grounded routes, entity schemas, and optional dev auth cookie.
type DiscoveryResult struct {
	Source  string // mcp_introspection | sitemap | explicit
	Pages   []PageContext
	Cookie  *devstate.Session
	BaseURL string
}

// DiscoverApp grounds the audit against a live GoFastr app via MCP introspection
// (`app_pages`, `app_entities`, `dev_users`, `dev_session`) with graceful fallback
// to `/sitemap.xml` and `/` when MCP introspection is not mounted.
func DiscoverApp(ctx context.Context, opts IntrospectionOptions) (DiscoveryResult, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	mcpKey := opts.MCPKey
	if opts.ProjectDir != "" {
		dir := devstate.Dir(opts.ProjectDir)
		if st, err := devstate.Read(dir); err == nil {
			if baseURL == "" && st.Addr != "" {
				baseURL = devstate.URL(st.Addr)
			}
			if mcpKey == "" && st.AppPID > 0 {
				mcpKey = devstate.Proof(dir, st.AppPID)
			}
		}
	}
	if baseURL == "" {
		return DiscoveryResult{}, errors.New("audit ui: --url or a running --dir project is required")
	}

	httpClient := opts.Client
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 8 * time.Second}
	}

	mcpURL := opts.MCPURL
	if mcpURL == "" {
		mcpURL = baseURL + "/mcp"
	}

	res := DiscoveryResult{BaseURL: baseURL}

	// Best-effort MCP introspection (app_pages + app_entities + dev_session).
	var entities map[string][]FieldSchema
	var mcpPages []PageContext
	if entMap, err := fetchMCPEntities(ctx, httpClient, mcpURL, mcpKey); err == nil {
		entities = entMap
	}
	if pages, err := fetchMCPPages(ctx, httpClient, mcpURL, mcpKey, entities); err == nil && len(pages) > 0 {
		mcpPages = pages
	}
	if opts.AsUser != "" && mcpKey != "" {
		if sess, err := mintDevSession(ctx, httpClient, mcpURL, mcpKey, opts.AsUser); err == nil && sess != nil {
			res.Cookie = sess
		}
	}

	// Explicit --pages wins over discovery, still enriched with MCP metadata when available.
	if len(opts.Pages) > 0 {
		res.Source = "explicit"
		byPath := make(map[string]PageContext, len(mcpPages))
		for _, p := range mcpPages {
			byPath[p.Path] = p
		}
		for _, p := range opts.Pages {
			norm := normalizeRoutePath(p)
			if existing, ok := byPath[norm]; ok {
				res.Pages = append(res.Pages, existing)
			} else {
				res.Pages = append(res.Pages, PageContext{
					Path:     norm,
					PageKind: inferPageKind(norm, "", nil),
				})
			}
		}
		return res, nil
	}

	if len(mcpPages) > 0 {
		res.Source = "mcp_introspection"
		res.Pages = mcpPages
		return res, nil
	}

	// Fallback: /sitemap.xml -> ["/"]
	sitemapPages, err := fetchSitemapPages(ctx, httpClient, baseURL)
	if err != nil {
		res.Source = "sitemap"
		res.Pages = []PageContext{{Path: "/", PageKind: "custom"}}
		return res, nil
	}
	res.Source = "sitemap"
	for _, p := range sitemapPages {
		res.Pages = append(res.Pages, PageContext{
			Path:     p,
			PageKind: inferPageKind(p, "", nil),
		})
	}
	return res, nil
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
	if err := json.Unmarshal(body, &rpc); err != nil {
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
		if c.Type == "text" && strings.HasPrefix(strings.TrimSpace(c.Text), "{") {
			var parsed map[string]any
			if err := json.Unmarshal([]byte(c.Text), &parsed); err == nil {
				return parsed, nil
			}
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
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		p, _ := m["path"].(string)
		if p == "" || strings.Contains(p, "{") || strings.Contains(p, ":") {
			// Skip parameterized routes without concrete IDs; list/dashboard/form roots stay covered.
			continue
		}
		if redir, _ := m["redirect_to"].(string); redir != "" {
			continue
		}
		p = normalizeRoutePath(p)
		if seen[p] {
			continue
		}
		seen[p] = true
		title, _ := m["title"].(string)
		src, _ := m["source"].(string)
		policies, _ := m["policies"].(float64)
		var layouts []string
		if rawLayouts, ok := m["layouts"].([]any); ok {
			for _, l := range rawLayouts {
				if s, ok := l.(string); ok {
					layouts = append(layouts, s)
				}
			}
		}
		entName, schema := matchEntityForRoute(p, entities)
		out = append(out, PageContext{
			Path:       p,
			Title:      title,
			PageKind:   inferPageKind(p, title, layouts),
			EntityName: entName,
			SourceFile: src,
			AuthScoped: policies > 0,
			Schema:     schema,
			Layouts:    layouts,
		})
	}
	return out, nil
}

func fetchMCPEntities(ctx context.Context, client *http.Client, mcpURL, devKey string) (map[string][]FieldSchema, error) {
	data, err := callMCPTool(ctx, client, mcpURL, devKey, "app_entities", nil)
	if err != nil {
		return nil, err
	}
	rawEntities, ok := data["entities"].([]any)
	if !ok {
		return nil, nil
	}
	out := make(map[string][]FieldSchema)
	for _, item := range rawEntities {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		if name == "" {
			continue
		}
		detail, err := callMCPTool(ctx, client, mcpURL, devKey, "app_entities", map[string]any{"name": name})
		if err != nil {
			out[strings.ToLower(name)] = nil
			continue
		}
		var fields []FieldSchema
		if rawFields, ok := detail["fields"].([]any); ok {
			for _, rf := range rawFields {
				fm, ok := rf.(map[string]any)
				if !ok {
					continue
				}
				fn, _ := fm["name"].(string)
				ft, _ := fm["type"].(string)
				req, _ := fm["required"].(bool)
				if fn != "" {
					fields = append(fields, FieldSchema{Name: fn, Type: ft, Required: req})
				}
			}
		}
		out[strings.ToLower(name)] = fields
	}
	return out, nil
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
	lower := strings.ToLower(path)
	for name, fields := range entities {
		if strings.Contains(lower, "/"+name) || strings.Contains(lower, "/"+name+"s") {
			return name, fields
		}
	}
	return "", nil
}

func inferPageKind(path, title string, layouts []string) string {
	lpath := strings.ToLower(path)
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

func normalizeRoutePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if u, err := url.Parse(p); err == nil && u.Path != "" {
		p = u.Path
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
