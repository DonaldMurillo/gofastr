# Agent-readiness

One option mounts `/mcp`; one more serves `/llms.txt`, an agent card, per-screen `llm.md`, markdown content negotiation, and `.well-known` discovery. During development, `gofastr dev` also wires dev MCP tools automatically (expose embedded framework docs explicitly with `framework.WithMCPTools(mcptools.Register)`).

Every production discovery surface is opt-in and additive: enable the full bundle in one call, or wire individual options.

## One-call setup

Pair `uihost.WithAgentReady` with `framework.WithMCP` (and optionally `framework.WithMCPTools(mcptools.Register)` to expose the embedded framework docs):

```go
package main

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func main() {
	site := app.NewApp("Acme")
	// register screens on site...

	host := uihost.New(site,
		uihost.WithPublicLLMMD(),
		uihost.WithAgentReady(uihost.AgentReadyConfig{
			BaseURL: "https://example.com",
			Title:   "Acme",
			Summary: "Acme billing console. MCP tools live at /mcp.",
			AgentCard: &uihost.AgentCardConfig{
				Name:        "Acme Agent",
				Description: "Operator agent for the Acme billing console.",
				MCPEndpoint: "/mcp",
			},
		}),
	)

	fwApp := framework.NewUIHostApp(host, framework.WithMCP())
	fwApp.Start(":8080")
}
```

That mounts `/mcp` (Streamable HTTP JSON-RPC + SSE), `/llms.txt`, `/.well-known/agent-card.json`, `/.well-known/mcp.json`, and `Link` response headers on every HTML page. Add `uihost.WithRobots(...)` alongside `WithAgentReady` and set `AgentReadyConfig.AllowAIBots` if you also want `/robots.txt` served with explicit AI-bot rules.

## Discovery & markdown surfaces

### `/llms.txt` and `/llms-full.txt`

Configure `/llms.txt` via `uihost.WithAgentReady` or standalone `uihost.WithLLMsTxt`:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework/uihost"
-->
```go
uihost.WithLLMsTxt("Acme", "A billing console.",
	[]uihost.LLMsTxtSection{
		{Title: "Docs", Links: []uihost.LLMsTxtLink{
			{Name: "Pages", URL: "/llm-pages.md", Notes: "every screen"},
			{Name: "API", URL: "/openapi.json"},
		}},
		{Title: "Optional", Links: []uihost.LLMsTxtLink{
			{Name: "Changelog", URL: "/changelog.md"},
		}},
	})
```

- Set `WhenToUse` and `CLI` (`uihost.CLIToolConfig`) on `AgentReadyConfig` to add `## When to use` and `## CLI` sections directly in `/llms.txt`.
- When `WithPublicLLMMD()` is active and no sections are supplied, `/llms.txt` links `/llm-pages.md` automatically (plus `## API` / `## MCP` when `OpenAPIEndpoint` / `MCPEndpoint` are set).
- Serve a single-file full corpus at `/llms-full.txt` with `uihost.WithLLMsFullTxt(markdown)` or `AgentReadyConfig.FullText` (and link it from `Sections` so agents discover it). For a large corpus set `AgentReadyConfig.FullTextFunc` instead: the host calls it once, on the first request for `/llms-full.txt`, and serves that text until the process ends. It wins over `FullText` when both are set.

### Per-screen `llm.md` and Markdown content negotiation

With `uihost.WithPublicLLMMD()`, every screen serves a per-URL markdown view (`/about/llm.md`, `/products/42/llm.md`) built through the same `Load`, locale, SEO metadata, and policy chain as the HTML page. Policy-blocked routes return a metadata-free withheld doc or `404` matching the HTML status, and all page-markdown responses send `Cache-Control: private, no-store` with `Vary: Cookie`. The index at `/llm-pages.md` links `/api/llm.md` when the app serves it.

Concrete `/llm.md` URLs and negotiated Markdown use the page's error response when a screen fails. An ordinary `Load` error answers `404`. A panic in `Load` or an unhandled panic in `Render` answers `500`. Route resolver failures answer `404` for not-found and `500` for other errors.

The Markdown of a [shared page](shared-pages.md) is rendered without the visitor, like its HTML, but is not kept. A CDN that ignores `Vary: Accept` answers a request for Markdown with the HTML it kept, so point agents at the `/llm.md` URL.

#### Markdown content negotiation

Add `uihost.WithMarkdownNegotiation()` (or `AgentReadyConfig.ContentNegotiation`) alongside `WithPublicLLMMD()` so any page URL serves markdown directly when a client sends `Accept: text/markdown` with weight at least as high as HTML. Both HTML and markdown variants emit `Vary: Accept` so shared caches never mix them.

Unmatched routes automatically return RFC 9457 `application/problem+json` for JSON clients, markdown recovery links for `Accept: text/markdown` (when enabled), or your HTML 404 for browsers.
Markdown recovery includes sitemap and `llms.txt` links for the discovery routes you enable.

### A2A agent card & signed cards

Setting `AgentCard` serves `/.well-known/agent-card.json` (Agent2Agent v1.0 schema):

| Field | Purpose |
|---|---|
| `Name` | Agent display name (optional; defaults to `"GoFastr Agent"`) |
| `Description`, `Version` | Summary and version (default `"1.0.0"`) |
| `MCPEndpoint` | Advertises `/mcp` in `supportedInterfaces` + derived `mcp` skill |
| `A2AEndpoint` | Advertises `/a2a` instead of MCP (pair with `framework.WithA2A`, see [a2a.md](a2a.md)) |
| `DefaultInputModes`, `DefaultOutputModes` | MIME types (default `["text/plain"]`; per-skill overrides supported) |
| `SecuritySchemes` | OpenAPI-style auth schemes |
| `SigningKeys` | Signs the card with JWS (A2A §8.4) and publishes `/.well-known/jwks.json` |

**Signed agent cards:** pass `Ed25519` or `ECDSA` (P-256/P-384/P-521) keys in `SigningKeys`. List multiple keys during rotation. Signing requires an explicit pinned `BaseURL` (panics at boot otherwise, preventing host-header spoofing on a signed card).

### Robots, `Link` headers, and Organization JSON-LD

- **AI-bot robots:** When paired with `uihost.WithRobots(...)` (which mounts `/robots.txt`), `AgentReadyConfig.AllowAIBots` merges explicit crawler rules (`GPTBot`, `ClaudeBot`, `Google-Extended`, etc.) into `/robots.txt` without clobbering existing `Disallow` rules, and `ContentSignals` emits a `Content-Signal:` directive. When `framework.WithARD(...)` or `framework.WithRSL(...)` is mounted with a pinned `BaseURL` (or `RobotsConfig.AgentmapURL` / `RobotsConfig.LicenseURL` is set), `/robots.txt` also emits `Agentmap:` (ARD §5.1) and `License:` (RSL 1.0) directives. `WithAgentReady` does not mount `/robots.txt` by itself.
- **`Link` headers:** `WithAgentReady` (or `WithAgentLinkHeaders`) attaches `rel="sitemap"`, `rel="llms-txt"`, `rel="agent-card"`, `rel="ai-catalog"` & `rel="ard"` (when `framework.WithARD` is mounted), `rel="license"` (`application/rsl+xml`, when `framework.WithRSL` is mounted), `rel="service"`, `rel="service-desc"`, and `rel="alternate"` (`text/markdown`) headers on HTML responses. `framework.WithARD` and `framework.WithRSL` also emit matching `<link>` tags in every full page `<head>`.
- **Organization JSON-LD:** embed an `Organization` schema block in every full page `<head>` via `uihost.WithOrganization`:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework/uihost"
-->
```go
uihost.WithOrganization(uihost.OrganizationConfig{
	Name:  "Acme Inc",
	URL:   "https://example.com",
	Email: "support@example.com",
	Address: uihost.PostalAddress{
		Street: "1 Main St", Locality: "Springfield",
		Region: "IL", PostalCode: "62701", Country: "US",
	},
})
```

## MCP server, dev loop & auth

`framework.WithMCP()` mounts your app's MCP server at `/mcp` (Streamable HTTP) and serves `/.well-known/mcp.json` + MCP server cards.

- **Custom tools & docs:** pass `framework.WithMCPTools(fn)` to register custom `core/mcp` tools—or `framework.WithMCPTools(mcptools.Register)` (from `framework/docs/mcptools`) to expose `framework_docs_list`, `framework_docs_get`, and `framework_docs_search`. Set server instructions with `framework.WithMCPInstructions(text)`. See [MCP server](mcp.md) for annotations, resources, and prompts.
- **Introspection & control:** `framework.WithMCPIntrospection()` adds read-only runtime tools (`app_routes`, `app_plugins`, `app_batteries`, `app_modules`, `app_config`, `app_readiness`, `app_goroutine_leaks`, `app_routines`, `app_unmounted`; under `gofastr dev` also `app_pages`, `app_entities`, `app_find_route`) plus the contract catalog tools (`contracts_list`, `contracts_explain`, `contracts_capabilities`). `framework.WithMCPControl()` adds `app_module_enable`/`disable` gated behind `admin` by default (customize with `framework.WithMCPControlGate`). Argument and dependency refusals return `-32602`; module-store persistence errors are logged on the server and return `"internal tool error"`.
- **Live administrator introspection:** For production servers, use `framework.WithLiveAdminIntrospection(framework.LiveAdminIntrospectionConfig{...})` instead of enabling development mode or ungated `WithMCPIntrospection()`. It is off by default and unaffected by `GOFASTR_DEV`, `GOFASTR_DEV_MCP`, `GOFASTR_DEV_MCP_EXPOSE`, or `AppConfig.DebugEndpoints`. Both discovery (`GET /.admin/introspect` and MCP `tools/list`) and use (`GET /.admin/introspect/{section}` and MCP `tools/call` on `admin_introspect`) require an authenticated system administrator and fail closed whenever identity, role, scope, `access.Decider`, or a custom `Authorize` check is unavailable. It serves only a curated read-only set of redacted sections (`runtime`, `readiness`, `config`, `routes`, `modules`, `plugins`, `batteries`, `routines`, `unmounted`), excludes development tools (`contracts_verify`, `contracts_fix`), mutating controls (`app_module_enable`, `app_module_disable`), and raw goroutine stack dumps, and audits HTTP discovery/reads (allowed and denied), authorized MCP `tools/list` discovery, and every MCP `tools/call` dispatched to `admin_introspect` (allowed, denied, or invalid schema arguments) to structured logs, `audit_log` (when `WithAuditLog` is wired, under `entity="live_introspection"`), and any `Audit` callback. Malformed JSON-RPC envelopes (such as non-object or `null` `arguments`) are rejected by `core/mcp` before tool lookup; unauthorized callers and SSE notification checks are filtered without emitting audit events so shared `/mcp` endpoints do not flood audit storage.

### Live administrator introspection configuration

| Field | Default | Purpose |
|---|---|---|
| `Roles` | `[]string{"admin"}` (unless `Authorize` is set) | System administrator roles allowed to discover and read diagnostics (scope-restricted callers must also hold `access.RoleScope` for an admitting role). Set `Roles: []string{"admin"}` explicitly when pairing with `Authorize` to require both checks |
| `Authorize` | `nil` | Optional custom system-administrator check run after identity, embed-grant, `access.Decider`, and scope checks (fails closed on error or panic). When `Roles` is empty, replaces the default `admin` role check for unscoped callers (scope-restricted callers still require `access.RoleScope("admin")`) |
| `Redact` | `nil` | Optional post-redaction hook over a copy of each section payload (runs after built-in credential/DSN/control-byte redaction; fails closed on panic) |
| `Audit` | `nil` | Optional callback receiving `LiveAdminIntrospectionAuditEvent` for HTTP discovery/reads (allowed and denied), authorized MCP `tools/list` discovery, and dispatched MCP calls (allowed, denied, or invalid schema arguments) alongside structured logs and `audit_log` |
| `DisableHTTP` | `false` | Set `true` to skip mounting `/.admin/introspect` and `/.admin/introspect/{section}` and expose only the `admin_introspect` MCP tool; pair with `framework.WithMCP()` (or mount `app.MCP` on a custom transport) so the tool is reachable |

<!-- gofastr:compile
import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework"
)
-->
```go
app := framework.NewApp(
	framework.WithMCP(),
	framework.WithLiveAdminIntrospection(framework.LiveAdminIntrospectionConfig{
		Roles: []string{"admin", "sysadmin"},
		Audit: func(ctx context.Context, ev framework.LiveAdminIntrospectionAuditEvent) {
			_ = ctx
			_ = ev
		},
	}),
)
_ = app
```
- **Dev loop tools:** `gofastr dev` gives an agent the build state and output, a browser on the app, requests with their SQL and panics, read-only database queries, and the app's users to act as. `gofastr dev mcp` serves them over stdio, the build state and output even while the app is down. See [Dev loop and agents](dev-livereload.md#dev-loop-and-agents).
- **Dev loop auto-wiring:** under `gofastr dev` (`GOFASTR_DEV`), `/mcp`, introspection, control, `contracts_verify`/`contracts_fix` (only in a binary built with `-tags gofastr_dev`, as `gofastr dev` builds it), entity CRUD tools, and (when `battery/log` is mounted) `battery/log` tools activate automatically on loopback listeners (`GOFASTR_DEV_MCP=0` disables; non-loopback binds refuse dev tools unless `GOFASTR_DEV_MCP_EXPOSE=1`). An explicit `WithMCPControlGate` applies to both listing and calling control tools in development. Setting `GOFASTR_ENV` to `production`, `prod`, `live`, or `staging` disables development mode even with `GOFASTR_DEV=1` and `GOFASTR_DEV_MCP_EXPOSE=1`. Dev-implied tools (introspection, control, contract, dev-loop, and write CRUD tools; read CRUD tools are not marked dev-implied) carry `mcp.WithDevImplied` so `UnregisterDevImpliedTools` withdraws them together.

### Gating MCP tools & resources

Entity CRUD tools run through the same router as your HTTP API, so an agent passes the same session/JWT auth, RBAC, and `OwnerField`/tenant checks a user does—and `tools/list` hides tools a caller cannot invoke.

For directly registered tools, `Endpoint.MCPHandler` twins, or private `/mcp` endpoints:

- **Per-tool gate:** prefer `mcp.WithToolGate(gate)` as the idiomatic registration option (tools wrapped with `mcp.Gated(gate, handler)` are also filtered from `tools/list`, `ListToolsFor`, and `list_changed` notifications, whereas bare inline auth checks inside a handler leave the schema listed):

```go
app.MCP.RegisterTool("orders_refund", "Refund an order", schema, refundHandler,
	mcp.WithToolGate(auth.MCPRole("support")))
```
- **Whole-endpoint gate:** close the entire MCP data surface (`tools/*`, `resources/*`, `prompts/*`, keeping `initialize` and `ping` open) in one option:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
-->
```go
framework.NewApp(
	framework.WithMCP(),
	framework.WithMCPGate(framework.MCPRequireUser()),
)
```

- **Custom entity endpoint twins (`Endpoint.MCPHandler`):** require an authenticated caller (`framework.MCPRequireUser()`) by default unless `Endpoint.Public: true` is set. Setting `Endpoint.MCPGate` **replaces** that default check rather than running after it, so a custom `MCPGate` must enforce authentication itself (or call `framework.MCPRequireUser()`) whenever unauthenticated callers should be rejected.
- **Resources & MCP Apps:** gate sensitive resources with `mcp.WithResourceGate(gate)`. Use `framework.WithMCPApp(mcp.AppConfig{...})` to register interactive HTML widgets (`ui://` resources + CSP allowlists; see [Agent host](agent-host.md)). Wrapping `AppConfig.Handler` with `mcp.Gated` also gates the app's `ui://` resource and hides both the tool and resource from listings for refused callers.
- **Rich tool results:** return `mcp.ImageResult` for inline images or `mcp.ToolResult{Structured: ..., Content: ...}` for structured output alongside `mcp.WithOutputSchema`.

## Well-known & OAuth discovery endpoints

For a hosted MCP server with user consent, [delegated agent access](auth.md#delegated-agent-access) pairs `auth.AgentPlugin.Discovery()` with `Protect` and the authorization routes. For an external issuer, supply the metadata directly. `OAuthAuthorizationServerConfig.DeviceAuthorizationEndpoint` and `CodeChallengeMethodsSupported` advertise device authorization and PKCE methods when configured.

| Endpoint | Option / trigger |
|---|---|
| `/.well-known/api-catalog` | Automatic when entities are mounted (`/openapi.json`), or custom anchors via `framework.WithAPICatalog(...)` |
| `/.well-known/mcp.json` & `/.well-known/mcp/server-card.json` | `framework.WithMCP()` |
| `/.well-known/agent-skills/index.json` | Always served; populate via `framework.WithAgentSkills(...)` |
| `/.well-known/ai-catalog.json` & `/.well-known/ard.json` | `framework.WithARD(cfg)` (ARD v1.0; optional Registry API at `cfg.RegistryPath` & `did-web-v1` signing via `cfg.SigningKey`) |
| `/.well-known/did.json` | `framework.WithDIDWeb(cfg)` (or auto-mounted by `WithARD` when `SigningKey` is set) |
| `/plugin.json`, `/mcp.json` (when MCP servers are active) & `/.well-known/agent-plugins/<name>.zip` | `framework.WithAgentPlugin(cfg)` (Agent Plugins 1.1.0 portable bundle) |
| `/license.xml` | `framework.WithRSL(cfg)` (Really Simple Licensing 1.0 XML + `rel="license"` links & `robots.txt` `License:`) |
| `/ask` | `framework.WithNLWeb(cfg)` (NLWeb GET/POST JSON natural-language query endpoint) |
| `/.well-known/oauth-protected-resource` | `framework.WithOAuthProtectedResource(cfg)` (RFC 9728; requires HTTPS URLs) |
| `/.well-known/oauth-authorization-server` | `framework.WithOAuthAuthorizationServer(cfg)` (RFC 8414) |
| `/auth.md` | `framework.WithAuthMD(cfg)` |
| `/.well-known/http-message-signatures-directory` | `framework.WithWebBotAuth(cfg)` ([Web Bot Auth](web-bot-auth.md)) |
| `/.well-known/openai-apps-challenge` | `framework.WithOpenAIAppsChallenge(token)` (skipped when empty) |
| `/.well-known/ucp` / `/.well-known/acp.json` | `framework.WithUCP(cfg)` / `framework.WithACP(cfg)` |

Every well-known endpoint sets `X-Content-Type-Options: nosniff` directly, even when `WithoutDefaultMiddleware()` is used.

### Agentic Resource Discovery (ARD v1.0) & `did:web` signing

`framework.WithARD(cfg)` publishes an [Agentic Resource Discovery (ARD v1.0)](https://agenticresourcediscovery.org/spec/) manifest at both `/.well-known/ai-catalog.json` and `/.well-known/ard.json` with identical bytes, `Content-Type: application/ai-catalog+json; charset=utf-8`, and `Access-Control-Allow-Origin: *`.

By default, `WithARD` automatically includes entries for the app's mounted `WithMCP()` server card (listing only anonymous-visible MCP tools via `ListToolsFor`), the mounted `UIHost`'s `AgentCard`, `WithAgentSkills(...)` entries, `WithAgentPlugin(...)` archive, and `cfg.RegistryPath`. Explicit entries in `cfg.Entries` take precedence over auto-derived entries with the same `Identifier` or resolved `URL` (an explicit entry targeting the `WithAgentPlugin` archive URL still inherits the computed ZIP `sha256:` digest and version if omitted); set `DisableAutoEntries: true` to serve only `cfg.Entries`.

Setting `RegistryPath` (for example `"/ard"`) also mounts the ARD §5.3 Registry REST API (`POST <RegistryPath>/search`, `POST <RegistryPath>/explore`, `GET <RegistryPath>/agents`) with term filters, derived `publisher` filters, ARD Filter Path Profile JSONPath filters, SemVer / `updatedAt` latest-version selection, and optional `Referrals`.

Setting `SigningKey` (an ECDSA P-256 `crypto.Signer`) signs the catalog root (`typ: "ai-catalog+jws"`) and publisher trust manifests (`typ: "ai-catalog-trust-manifest+jws"`) for each entry whose `urn:air:<publisher>:` domain matches the host publisher and carries a `URL` or `Digest`, using detached ES256 JWS over JCS under AI Catalog's `did-web-v1` profile. It automatically publishes the public JWK under `assertionMethod` at `/.well-known/did.json`. Signing requires a pinned `AppConfig.BaseURL`. Use `framework.WithDIDWeb(cfg)` to serve `/.well-known/did.json` directly or add extra keys and service endpoints.

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
-->
```go
framework.WithARD(framework.ARDConfig{
	Publisher: "example.com",
	Host: &framework.ARDHost{
		DisplayName:      "Acme",
		Identifier:       "did:web:example.com",
		DocumentationURL: "https://example.com/docs/",
	},
	RegistryPath: "/ard",
	Entries: []framework.ARDEntry{{
		Identifier:   "urn:air:example.com:mcp/billing",
		DisplayName:  "Acme Billing MCP",
		Type:         framework.ARDTypeMCPServerCard,
		URL:          "/.well-known/mcp/server-card.json",
		Capabilities: []string{"invoices_list", "invoices_get"},
		Description:  "MCP server for reading Acme billing invoices.",
		RepresentativeQueries: []string{
			"list my unpaid Acme invoices",
			"look up invoice status for a customer",
		},
	}},
})
```

When mounted alongside `uihost.UIHost`, `WithARD` automatically wires `rel="ai-catalog"` and `rel="ard"` into HTML `<head>` `<link>` tags, HTTP `Link` response headers (when `WithAgentReady` or `WithAgentLinkHeaders` is active), and `/robots.txt` (`Agentmap:` when `WithRobots` is paired with a pinned `BaseURL` on `UIHost` or `AppConfig.BaseURL`, or `RobotsConfig.AgentmapURL`).

### Agent Plugins 1.1.0, RSL 1.0, and NLWeb

- **Agent Plugins 1.1.0 (`framework.WithAgentPlugin`):** serves `/plugin.json`, a deterministic `application/agent-plugins+zip` archive at `/.well-known/agent-plugins/<name>.zip` bundling `plugin.json`, optional `mcp.json`, and `skills/<skill>/SKILL.md`, plus `/mcp.json` whenever `MCPServers` is configured or `WithMCP()` is active without `DisableAutoMCP`.
- **Really Simple Licensing 1.0 (`framework.WithRSL`):** serves `application/rsl+xml; charset=utf-8` at `/license.xml` (or `cfg.Path`) declaring machine-readable AI usage permissions/prohibitions and compensation terms, and wires `rel="license"` into HTML `<head>`, HTTP `Link` headers (when `WithAgentReady` or `WithAgentLinkHeaders` is active), and `/robots.txt` (`License:` when `WithRobots` is paired with a pinned `BaseURL` or `RobotsConfig.LicenseURL`).
- **NLWeb (`framework.WithNLWeb`):** mounts `GET` and `POST` at `/ask` (or `cfg.Path`), accepting `query`, `site`, `prev`, `decontextualized_query`, `query_id`, `mode` (`list`, `summarize`, or `generate`), and `streaming`. Responses return Schema.org JSON (`application/json`); explicit `streaming=true`/`1` is rejected with `400 INVALID_ARGUMENT` (GoFastr keeps SSE strictly push-only on `/__gofastr/sse`).

<!-- gofastr:compile
import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework"
)
-->
```go
_ = framework.NewApp(
	framework.WithConfig(framework.AppConfig{BaseURL: "https://example.com"}),
	framework.WithMCP(),
	framework.WithDIDWeb(framework.DIDWebConfig{Domain: "example.com"}),
	framework.WithAgentPlugin(framework.AgentPluginConfig{
		Name:        "acme",
		Description: "Acme portable agent plugin",
		License:     "MIT",
	}),
	framework.WithRSL(framework.RSLConfig{
		Contents: []framework.RSLContent{{
			URL: "/",
			Licenses: []framework.RSLLicense{{
				PermitsUsage:   []string{"search", "ai-input"},
				ProhibitsUsage: []string{"ai-train"},
			}},
		}},
	}),
	framework.WithNLWeb(framework.NLWebConfig{
		Query: func(ctx context.Context, req framework.NLWebRequest) ([]framework.NLWebResult, error) {
			return nil, nil
		},
	}),
)
```

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
-->
```go
framework.WithAPICatalog(framework.APICatalogEntry{
	Anchor:      "/api",
	ServiceDesc: "/api/openapi.json",
	ServiceDoc:  "/api/docs",
	Status:      "/healthz",
})
```

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
-->
```go
framework.WithOAuthProtectedResource(framework.OAuthProtectedResourceConfig{
	Resource:             "https://api.example.com",
	AuthorizationServers: []string{"https://auth.example.com"},
	ScopesSupported:      []string{"read", "write"},
})
```

## Base URL & proxy trust

`uihost` discovery URLs (`/llms.txt`, unsigned `/.well-known/agent-card.json`, `Link` headers, and `/robots.txt` `Agentmap:` / `License:` directives) resolve in order: `WithAgentReady{BaseURL}`, then `WithSitemap{BaseURL}`, then `AppConfig.BaseURL` (forwarded by `App.Mount`), then request scheme + `r.Host` (except `/robots.txt`, which omits `Agentmap:` and `License:` unless a pinned `BaseURL` or explicit `RobotsConfig.AgentmapURL` / `LicenseURL` is set). Signed agent cards (`AgentCardConfig.SigningKeys`) still require an explicit `WithAgentReady{BaseURL}` or `WithSitemap{BaseURL}` on `UIHost`. Framework-owned well-known endpoints (`/.well-known/api-catalog`, `/.well-known/mcp.json`, `/.well-known/mcp/server-card.json`, `/.well-known/agent-skills/index.json`, `/.well-known/ai-catalog.json`, `/.well-known/ard.json`, `/.well-known/did.json`, `/plugin.json`, `/mcp.json`, `/.well-known/agent-plugins/<name>.zip`, `/license.xml`, `/ask`, `/.well-known/ucp`, etc.) read `AppConfig.BaseURL` (not `WithAgentReady.BaseURL`), then fall back to request scheme + `r.Host`.

For static exports (`App.ExportStatic`), set `AppConfig.BaseURL` so exported discovery files carry absolute URLs. With `WithARD` and `WithMCP`, call `App.InitPlugins` before `App.ExportStatic`: the ARD catalog lists the app's MCP tools, which `InitPlugins` registers, so a pinned export before it returns an error instead of a partial list. An export through `App.Start` (`gofastr export`) has already done this, and `ARDConfig.DisableAutoEntries` needs no tool list. Signed ARD (`ARDConfig.SigningKey`) and signed Agent Card (`AgentCardConfig.SigningKeys`) static exports require an apex deploy (`basePath` `""` or `"/"`) because W3C `did:web` (`/.well-known/did.json`) and signed card `jku` (`/.well-known/jwks.json`) resolve at the origin root. `ExportStatic` appends per-path `Content-Type` (such as `application/ai-catalog+json`, `application/did+ld+json`, and `application/rsl+xml`) and `Access-Control-Allow-Origin: *` rules to the generated `_headers` file (consumed by Cloudflare Pages and Netlify); on static hosts that do not read `_headers` (such as S3/CloudFront, nginx, or GitHub Pages), configure equivalent response headers for `/.well-known/*` and `/license.xml`.

Apps from `gofastr init` and `gofastr generate app` pass `APP_BASE_URL` to `AppConfig.BaseURL`, so set it to the public origin when you deploy. Unset, the well-known endpoints use the request.

Behind a TLS-terminating proxy, set `BaseURL` (on `AppConfig.BaseURL`, and `WithAgentReady` if you mount `UIHost` standalone) or list the proxy in `AppConfig.TrustedProxies` for framework-owned discovery endpoints (such as `/.well-known/mcp.json`) and `uihost.WithTrustedProxies` for `uihost` discovery surfaces so `X-Forwarded-Proto` is trusted. `X-Forwarded-Host` is deliberately **not** honored from any caller (reflecting it into `Link` headers or discovery docs enables cache poisoning); always set `BaseURL` when a proxy rewrites the host.

## Granular options

| Option | Serves |
|---|---|
| `uihost.WithAgentReady(cfg)` | Bundle: `/llms.txt`, agent card, `Link` headers, and AI-bot robots rules (when `AgentReadyConfig.AllowAIBots` is set and paired with `uihost.WithRobots`) |
| `uihost.WithLLMsTxt(...)` / `WithLLMsFullTxt(...)` | `/llms.txt` or `/llms-full.txt` standalone |
| `uihost.WithAgentCard(cfg)` | `/.well-known/agent-card.json` (+ `/.well-known/jwks.json` if signed) |
| `uihost.WithAgentLinkHeaders()` | `Link:` headers on HTML pages |
| `uihost.WithMarkdownNegotiation()` | `Accept: text/markdown` negotiation (needs `WithPublicLLMMD`) |
| `uihost.WithOrganization(cfg)` | Organization JSON-LD in `<head>` |
| `framework.WithMCP()` | `/mcp` + MCP server card & manifest |
| `framework.WithARD(cfg)` | ARD v1.0 manifest at `/.well-known/ai-catalog.json` & `/.well-known/ard.json` (+ optional `POST /search`, `POST /explore`, `GET /agents` at `RegistryPath` & `did-web-v1` signing) |
| `framework.WithDIDWeb(cfg)` | W3C `did:web` DID Document at `/.well-known/did.json` |
| `framework.WithAgentPlugin(cfg)` | Agent Plugins 1.1.0 `/plugin.json`, `/.well-known/agent-plugins/<name>.zip`, and `/mcp.json` (when MCP servers are configured or `WithMCP()` is active) |
| `framework.WithRSL(cfg)` | RSL 1.0 XML license at `/license.xml` + `rel="license"` links and `robots.txt` `License:` |
| `framework.WithNLWeb(cfg)` | NLWeb natural-language query endpoint at `GET`/`POST /ask` (Schema.org JSON; `streaming=true` returns `400`) |
| `framework.WithMCPIntrospection()` | Read-only `app_*` and `contracts_*` tools |
| `framework.WithLiveAdminIntrospection(cfg)` | Admin-gated, redacted, audited live diagnostics (`/.admin/introspect` + `admin_introspect` MCP tool) |
| `framework.WithMCPTools(register)` | Custom MCP tools (pass `mcptools.Register` for `framework_docs_*`) |
| `framework.WithMCPControl()` | Admin-gated `app_module_enable` / `app_module_disable` |
| `framework.WithMCPGate(gate)` | Endpoint-wide MCP auth gate |
| `framework.WithMCPApp(cfg)` | MCP App `ui://` widget resource + tool |
| `framework.WithA2A(cfg)` | A2A v1.0 task exchange at `/a2a` ([a2a.md](a2a.md)) |

## What this does not cover

- **A2A task execution requires `framework.WithA2A`.** The agent card alone advertises `/mcp`; add `WithA2A` if you want full A2A task streaming and push notifications.
- **DNS-AID** is a DNS TXT record managed at your registrar, not by your Go binary.
- **x402 / MPP payments** require an external payment backend and middleware beyond discovery docs.

## Common mistakes

- **Advertising `/mcp` on the agent card without calling `framework.WithMCP()`.** `WithAgentReady` only publishes discovery metadata; call `framework.WithMCP()` to actually mount `/mcp`.
- **Enabling `WithMarkdownNegotiation` without `WithPublicLLMMD`.** Negotiated markdown relies on the per-screen renderer and falls back to HTML without `WithPublicLLMMD`.
- **Calling `WithMCP()` and manually mounting `/mcp`.** Route conflict panics at startup—pick one.
- **Serving `/llms-full.txt` without linking it in `/llms.txt`.** Agents read `/llms.txt` first; add an entry pointing to `/llms-full.txt`.
- **Signing the agent card or ARD catalog without setting `BaseURL`.** `AgentCardConfig.SigningKeys` requires an explicit `WithAgentReady{BaseURL}` or `WithSitemap{BaseURL}` on `UIHost`, and `ARDConfig.SigningKey` requires `AppConfig.BaseURL`; both panic at boot if unpinned.
- **Setting both `URL` and `Data` (or neither) on a `framework.ARDEntry`.** ARD §4.3 requires value-or-reference mutual exclusivity; `WithARD` panics at option construction time on invalid entries, duplicate `(Identifier, Version)` pairs, or mismatched trust manifest `Signature.Signer` / `Contributor`.
- **Checking auth inline inside a tool handler instead of `mcp.WithToolGate` or `mcp.Gated`.** Bare handler-body checks run only at `tools/call` and leave the tool's schema visible in `tools/list` and `list_changed` notifications; pass `mcp.WithToolGate` (or wrap with `mcp.Gated`) so unauthorized callers cannot discover or invoke the tool.
