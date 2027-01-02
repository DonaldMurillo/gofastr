package framework

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/static"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
	"github.com/DonaldMurillo/gofastr/internal/redirecturl"
)

const (
	envExport     = "GOFASTR_EXPORT"
	envExportBase = "GOFASTR_EXPORT_BASE"
	envExportRun  = "GOFASTR_EXPORT_RUN"
)

// ExportReceiptFile is the receipt Start writes into the export
// directory when GOFASTR_EXPORT_RUN is set: {"run": <id>, "pages": <n>}.
const ExportReceiptFile = ".gofastr-export.json"

type exportReceipt struct {
	Run   string `json:"run"`
	Pages int    `json:"pages"`
}

func writeExportReceipt(dir, run string, pages int) error {
	if run == "" {
		return nil
	}
	body, err := json.Marshal(exportReceipt{Run: run, Pages: pages})
	if err != nil {
		return err
	}
	return fileperm.WriteOwnerOnly(filepath.Join(dir, ExportReceiptFile), body)
}

// ExportStatic renders every route of the mounted uihost.UIHost, and the
// assets the runtime needs, to dir as static files. basePath is the URL
// subpath the site is served under, "" or "/" for an apex deploy. A
// trailing slash is removed. It returns an error when no UIHost is
// mounted or when basePath is not a clean absolute URL path. It also returns
// one when WithARD would publish the WithMCP tool list, AppConfig.BaseURL is
// set and InitPlugins, which registers those tools, has not succeeded yet.
func (a *App) ExportStatic(ctx context.Context, dir, basePath string) error {
	_, err := a.exportStatic(ctx, dir, basePath)
	return err
}

func (a *App) exportStaticPages(ctx context.Context, dir, basePath string) (int, error) {
	res, err := a.exportStatic(ctx, dir, basePath)
	return len(res.Pages), err
}

func (a *App) exportStatic(ctx context.Context, dir, basePath string) (static.Result, error) {
	if a.ardListsMCPTools() && a.Config.BaseURL != "" && !a.initialized.Load() {
		return static.Result{}, errors.New("framework: ExportStatic writes the app's MCP tools into the ARD catalog, and InitPlugins registers them: call App.InitPlugins before App.ExportStatic, or set ARDConfig.DisableAutoEntries")
	}
	a.mountStaticExportDiscovery()
	for _, m := range a.Mountables() {
		if host, ok := m.(*uihost.UIHost); ok {
			var contributors []static.Contributor
			for _, b := range a.Batteries.registered() {
				if c, ok := b.(static.Contributor); ok {
					contributors = append(contributors, c)
				}
			}
			contributors = append(contributors, &appDiscoveryExportContributor{app: a, host: host, basePath: basePath})
			return (&static.Builder{
				Host: host, OutDir: dir, BasePath: basePath, Handler: a.router, Contributors: contributors,
				ContentSecurityPolicy: a.Config.SecurityHeaders.ContentSecurityPolicy,
				TrustedTypesPolicies:  a.Config.SecurityHeaders.TrustedTypesPolicies,
				NoTrustedTypes:        a.Config.SecurityHeaders.NoTrustedTypes,
				MediaSources:          a.Config.SecurityHeaders.MediaSources,
				ConnectSources:        a.Config.SecurityHeaders.ConnectSources,
			}).Build(ctx)
		}
	}
	return static.Result{}, fmt.Errorf("framework: ExportStatic requires a mounted uihost.UIHost")
}

type appDiscoveryExportContributor struct {
	app      *App
	host     *uihost.UIHost
	basePath string
	headers  []static.HeaderRule
}

func (*appDiscoveryExportContributor) ExportStart(context.Context) error { return nil }
func (*appDiscoveryExportContributor) ExportPage(string, string) error   { return nil }
func (c *appDiscoveryExportContributor) ExportHeaders() []static.HeaderRule {
	return c.headers
}

func (a *App) discoveryExportPaths(host *uihost.UIHost) []string {
	var paths []string
	if a.ard != nil {
		paths = append(paths, ARDCatalogPath, ARDManifestPath)
	}
	if a.didWeb != nil || (a.ard != nil && a.ardSigner != nil) {
		paths = append(paths, DIDWebPath)
	}
	if a.rsl != nil {
		paths = append(paths, a.rsl.routePath())
	}
	paths = append(paths, a.agentPluginExportPaths()...)
	if a.authMD != nil {
		paths = append(paths, "/auth.md")
	}
	if len(a.apiCatalog) > 0 || len(a.Registry.All()) > 0 {
		paths = append(paths, "/.well-known/api-catalog")
	}
	if a.mcpAutoMount && !a.mcpMountDevImplied {
		paths = append(paths, "/.well-known/mcp/server-card.json", "/.well-known/mcp.json")
	}
	if len(a.agentSkills) > 0 {
		paths = append(paths, "/.well-known/agent-skills/index.json")
	}
	return append(paths, uiHostDiscoveryExportPaths(host)...)
}

func uiHostDiscoveryExportPaths(host *uihost.UIHost) []string {
	if host == nil {
		return nil
	}
	var paths []string
	if _, _, _, ok := host.AgentCardSummary(); ok {
		paths = append(paths, "/.well-known/agent-card.json")
	}
	if host.AgentCardSigned() {
		paths = append(paths, "/.well-known/jwks.json")
	}
	return paths
}

func (a *App) agentPluginExportPaths() []string {
	if a.agentPlugin == nil {
		return nil
	}
	paths := []string{AgentPluginManifestPath}
	if a.hasAgentPluginMCP() {
		paths = append(paths, AgentPluginMCPPath)
	}
	return append(paths, a.agentPlugin.archivePath())
}

func extractDiscoveryHeaderRule(path string, h http.Header) (static.HeaderRule, bool) {
	var kvs [][2]string
	if ct := strings.TrimSpace(h.Get("Content-Type")); ct != "" {
		kvs = append(kvs, [2]string{"Content-Type", ct})
	}
	if cors := strings.TrimSpace(h.Get("Access-Control-Allow-Origin")); cors != "" {
		kvs = append(kvs, [2]string{"Access-Control-Allow-Origin", cors})
	}
	if len(kvs) == 0 {
		return static.HeaderRule{}, false
	}
	return static.HeaderRule{Path: path, Headers: kvs}, true
}

func (c *appDiscoveryExportContributor) ExportFiles(ctx context.Context) (map[string][]byte, error) {
	a := c.app
	c.headers = nil
	paths := a.discoveryExportPaths(c.host)
	if len(paths) == 0 {
		return nil, nil
	}
	pinned := strings.TrimRight(a.Config.BaseURL, "/")
	if pinned == "" {
		slog.Warn("framework: ExportStatic skipped framework discovery files because AppConfig.BaseURL is unset; set AppConfig.BaseURL to export discovery documents with absolute URLs", "skipped", len(paths))
		return nil, nil
	}
	cleanBasePath := strings.TrimRight(c.basePath, "/")
	if a.ard != nil && a.ardSigner != nil && cleanBasePath != "" {
		return nil, fmt.Errorf("framework: ExportStatic with ARDConfig.SigningKey requires an apex deploy (empty or \"/\" basePath) because did:web resolves /.well-known/did.json at the origin root, not under %q", cleanBasePath)
	}
	if c.host != nil && c.host.AgentCardSigned() && cleanBasePath != "" {
		return nil, fmt.Errorf("framework: ExportStatic with signed AgentCard requires an apex deploy (empty or \"/\" basePath) because /.well-known/jwks.json and signed card jku are pinned at the origin root, not under %q", cleanBasePath)
	}
	exportBase := redirecturl.JoinBase(pinned, cleanBasePath)
	reqCtx := withWellKnownExportBase(ctx, exportBase)
	files := make(map[string][]byte, len(paths))
	for _, p := range paths {
		rec := httptest.NewRecorder()
		a.router.ServeHTTP(rec, httptest.NewRequestWithContext(reqCtx, http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			return nil, fmt.Errorf("framework: static export GET %s answered %d", p, rec.Code)
		}
		files[p] = rec.Body.Bytes()
		if rule, ok := extractDiscoveryHeaderRule(p, rec.Header()); ok {
			c.headers = append(c.headers, rule)
		}
	}
	if a.ard != nil && a.ardSigner != nil {
		body, err := a.renderStaticSignedARDManifest(exportBase)
		if err != nil {
			return nil, fmt.Errorf("framework: static export signed ARD catalog: %w", err)
		}
		files[ARDCatalogPath] = body
		files[ARDManifestPath] = body
	}
	return files, nil
}
