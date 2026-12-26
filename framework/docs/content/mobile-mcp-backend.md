# Mobile apps with a hosted MCP backend

A GoFastr backend can serve both a native iOS/Android app and external MCP hosts (such as ChatGPT or Claude) from one deployed server. The phone stays an ordinary HTTPS client that syncs user-owned state with your backend; the deployed GoFastr server owns the database, authentication, per-user authorization, REST/custom APIs, and the public `/mcp` endpoint.

Phones sit behind carrier-grade NAT, shifting Wi-Fi/cellular addresses, and OS background suspension, so a mobile binary cannot act as a dependable public MCP server that an external host connects back to. Hosting `/mcp` on the backend keeps external tool connectivity reliable without exposing any listening service on the device.

## Architecture

Both clients converge on the same authenticated GoFastr backend and database:

```text
+-----------------------+              HTTPS API (JSON / auth)              +-----------------------------+
| Native mobile app     | ------------------------------------------------> | Deployed GoFastr backend    |
| (iOS / Android)       | <------------------------------------------------ | (public HTTPS origin)       |
| - local UI & cache    |   user-owned state, sync, optional model proxy    | - battery/auth + RBAC       |
| - optional local STT  |                                                   | - OwnerField-scoped data    |
| - no listening server |                                                   | - REST / custom endpoints   |
+-----------------------+                                                   | - /mcp (narrow MCP tools)   |
                                                                            +-----------------------------+
+-----------------------+              HTTPS POST /mcp (MCP auth)                   ^             |
| External MCP host     | ----------------------------------------------------------+             |
| (ChatGPT, Claude, …)  | <-----------------------------------------------------------------------+
| - model & chat UI     |                    JSON-RPC tool results (scoped to user)
+-----------------------+
```

| Surface | Role | Hosts a public server? | Model / API billing |
|---|---|---|---|
| **GoFastr backend** | Owns database state, user auth, `Scope.OwnerField` isolation, HTTPS APIs, and `/mcp` tools | Yes — deployed behind HTTPS | None for MCP itself; only if you add an optional model proxy endpoint |
| **Native mobile app** | Ordinary HTTPS client calling your backend APIs and caching user data locally | No — never exposes a listening MCP server | None for backend CRUD; local OS speech-to-text is on-device |
| **External MCP host** (ChatGPT, Claude) | MCP client that calls your deployed `/mcp` tools on behalf of the signed-in user | Connects outbound to your `/mcp` | Owned by the user's MCP host plan, not your backend |
| **In-app voice / assistant** *(optional, separate)* | Embedded UX inside the mobile app | Calls your backend or runs locally | Local speech + deterministic commands cost $0; hosted model APIs add provider billing |

## Shared backend example

Mount one `framework.App` with owner-scoped entities, `framework.WithMCP()`, a whole-endpoint auth gate, narrowly scoped custom tools, and RFC 9728 OAuth protected-resource metadata:

<!-- gofastr:compile
import (
	"context"
	"database/sql"
	"fmt"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
)

var db *sql.DB
-->
```go
crudEnabled := true
app := framework.NewApp(
	framework.WithDB(db),
	framework.WithMCP(),
	framework.WithMCPGate(framework.MCPRequireUser()),
	framework.WithOAuthProtectedResource(framework.OAuthProtectedResourceConfig{
		Resource:             "https://api.example.com/mcp",
		AuthorizationServers: []string{"https://auth.example.com"},
		ScopesSupported:      []string{"tasks:read", "tasks:write"},
	}),
)

// The native app uses REST CRUD (/tasks, /tasks/{id}) and external MCP hosts
// use the matching generated tools — both enforce Scope.OwnerField.
app.Entity("tasks", framework.EntityConfig{
	Fields: []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "done", Type: schema.Bool},
	},
	Scope: &framework.ScopeConfig{
		OwnerField: "user_id",
	},
	Exposure: &framework.ExposureConfig{
		CRUD: &crudEnabled,
		MCP:  true,
	},
})

// Register narrowly scoped custom actions beside entity tools.
app.MCP.RegisterTool(
	"tasks_open_count",
	"Count open tasks for the signed-in user",
	map[string]any{"type": "object", "additionalProperties": false},
	func(ctx context.Context, _ map[string]any) (any, error) {
		user := auth.GetCurrentUser(ctx)
		if user == nil {
			return nil, fmt.Errorf("authentication required")
		}
		var n int
		err := app.DB.QueryRowContext(
			ctx,
			"SELECT COUNT(*) FROM tasks WHERE user_id = ? AND done = 0",
			user.GetID(),
		).Scan(&n)
		if err != nil {
			return nil, err
		}
		return mcp.ToolResult{
			Structured: map[string]any{"open_tasks": n},
			Content:    []mcp.Content{mcp.TextContent(fmt.Sprintf("%d open tasks", n))},
		}, nil
	},
	mcp.WithToolGate(auth.MCPUser()),
	mcp.WithAnnotations(mcp.Annotations{
		Title:           "Count open tasks",
		ReadOnlyHint:    mcp.Bool(true),
		DestructiveHint: mcp.Bool(false),
		IdempotentHint:  mcp.Bool(true),
		OpenWorldHint:   mcp.Bool(false),
	}),
)
```

With this layout:

1. **Mobile clients** authenticate through [Authentication](auth.md) (or your identity provider) and call `/tasks` and your custom HTTPS routes. When the mobile app creates or completes a task, the change lives in the backend database immediately.
2. **External MCP hosts** connect to `https://api.example.com/mcp`, discover authorization metadata from `/.well-known/oauth-protected-resource`, and invoke only the tools allowed for that signed-in user.
3. **Both paths share one source of truth** and one authorization model without duplicating business rules or opening inbound connections to a phone.

## Configuration reference

The options below wire the shared backend. `framework.WithOAuthProtectedResource` publishes discovery metadata only — request authentication and bearer-token validation happen in your auth middleware before `/mcp` runs.

| Option / field | Required | Default | Purpose & canonical reference |
|---|---|---|---|
| `framework.WithDB(db)` | Yes (for entities/SQL) | `nil` | Attaches the shared `*sql.DB` backing both mobile REST routes and `/mcp` tools ([Entity declarations](entity-declarations.md)). |
| `framework.WithMCP()` | Yes | Off | Mounts the remote Streamable HTTP/SSE MCP server at `/mcp` plus `/.well-known/mcp.json` ([Agent-readiness](agent-ready.md), [MCP server](mcp.md)). |
| `framework.WithMCPGate(gate)` | Recommended | Open (entity routes still require auth) | Whole-endpoint gate (`framework.MCPRequireUser()` or `auth.MCPUser()`) applied to `tools/*`, `resources/*`, and `prompts/*` ([Agent-readiness](agent-ready.md), *Gating MCP tools & resources*). |
| `framework.WithOAuthProtectedResource(cfg)` | For OAuth MCP hosts | Off | Serves RFC 9728 metadata at `/.well-known/oauth-protected-resource` (`Resource` and `AuthorizationServers` must be `https://` URLs; `ScopesSupported` optional). Does **not** validate tokens itself — pair with auth middleware ([Agent-readiness](agent-ready.md), *Well-known & OAuth discovery endpoints*; [Authentication](auth.md)). |
| `framework.ScopeConfig.OwnerField` | Yes (per-user data) | Empty (not owner-isolated) | Enforces per-user row ownership on both REST CRUD and generated MCP entity tools ([Entity declarations](entity-declarations.md)). |
| `framework.ExposureConfig.MCP` | Per entity | `false` | Exposes generated CRUD MCP tools for an entity alongside its REST endpoints ([Entity declarations](entity-declarations.md)). |
| `mcp.WithToolGate(gate)` | Per custom tool | None | Hides restricted custom tools from `tools/list` and blocks `tools/call` ([MCP server](mcp.md#gating)). |
| `mcp.WithAnnotations(a)` | Recommended | Omitted (`nil` fields) | Declares `ReadOnlyHint`, `DestructiveHint`, `IdempotentHint`, and `OpenWorldHint` via `mcp.Bool(...)` ([MCP server](mcp.md#tool-annotations)). |
| `AppConfig.TrustedProxies` | Behind TLS proxy | Empty (proxy headers untrusted) | Allows `X-Forwarded-Proto` from trusted reverse proxies ([Agent-readiness](agent-ready.md), *Base URL & proxy trust*). |
| `framework.WithSecret` / `GOFASTR_SECRET` | Multi-replica | Random per process | Shared HMAC key for sessions and cross-replica MCP list cursors ([Deployment](deploy.md), [MCP server](mcp.md#pagination)). |

## Deployment and network requirements

External MCP hosts connect over the public internet and enforce strict transport rules:

- **Public HTTPS origin:** Deploy the GoFastr binary behind a TLS-terminating reverse proxy or serve HTTPS directly with `framework.WithTLS` (see [Deployment](deploy.md)). RFC 9728 metadata (`framework.WithOAuthProtectedResource`) requires `https://` URLs.
- **Proxy headers and canonical URLs:** When terminating TLS at a proxy, set `AppConfig.TrustedProxies` (and `BaseURL` on discovery bundles; see *Base URL & proxy trust* in [Agent-readiness](agent-ready.md)) so `X-Forwarded-Proto` is honored and `X-Forwarded-Host` cannot spoof discovery links.
- **Multi-replica cursors and streams:** Set `GOFASTR_SECRET` (or `framework.WithSecret`) when running more than one replica so MCP pagination cursors validate across instances. SSE notifications (`GET /mcp` and `subscriptions/listen`) are process-local, so use sticky routing for `/mcp` or design clients to tolerate reconnects (see [MCP server](mcp.md#common-mistakes)).
- **Local network vs. internet hosts:** Serving over LAN mDNS (`LocalCA` in [Local network](local-network.md)) works for phones on the same Wi-Fi, not for cloud-hosted ChatGPT or Claude connectors. Cloud connectors require a publicly routable HTTPS hostname with a publicly trusted certificate.

## Authentication and OAuth status

External MCP connectors (ChatGPT, Claude) require OAuth for user-authenticated remote MCP servers rather than raw API keys or custom headers:

- **Available today:** `framework.WithOAuthProtectedResource` serves RFC 9728 metadata (`/.well-known/oauth-protected-resource`) pointing external MCP hosts at an external OAuth 2.1 authorization server, and `framework.WithOAuthAuthorizationServer` publishes RFC 8414 metadata (`/.well-known/oauth-authorization-server`). Your request middleware validates the bearer token and populates the caller on `ctx` before `/mcp` runs (see [Authentication](auth.md) and [Access control](access-control.md)).
- **Tracked upstream:** Making `battery/auth` act as its own built-in OAuth 2.1 authorization server for `/mcp` (authorization/consent UI, PKCE, token issuance and refresh rotation, Dynamic Client Registration, RFC 8707 resource binding, `401 WWW-Authenticate`, and per-tool `securitySchemes`) is tracked in [issue #832](https://github.com/DonaldMurillo/gofastr/issues/832).

## Per-user authorization and safe tool design

Treat `/mcp` as an untrusted remote API surface with the same boundaries as your mobile HTTPS API:

- **Gate the endpoint and every tool:** Set `framework.WithMCPGate(framework.MCPRequireUser())` to keep unauthenticated callers out of `tools/*`, `resources/*`, and `prompts/*`, and attach `mcp.WithToolGate` (such as `auth.MCPUser()` or `auth.MCPRole(...)`) on custom tools so refused callers do not see restricted tools in `tools/list`.
- **Scope every user-owned entity:** Always declare `Scope.OwnerField` on per-user entities (see [Entity declarations](entity-declarations.md)). Never take `user_id` as a tool argument and never trust `mcp.RequestMeta` (for example `openai/subject`) for identity—read the authenticated principal from `auth.GetCurrentUser(ctx)`.
- **Keep tools narrow and explicit:** Expose task-oriented actions with strict `inputSchema` (`additionalProperties: false`, explicit `required` keys) rather than generic SQL, arbitrary URL fetch, or bulk-admin tools.
- **Set behavioral annotations explicitly:** Pass `mcp.WithAnnotations` with `mcp.Bool(...)` for `ReadOnlyHint`, `DestructiveHint`, `IdempotentHint`, and `OpenWorldHint`. MCP hosts treat an omitted `DestructiveHint` as potentially destructive and prompt accordingly.
- **Return concise, least-privilege payloads:** Return only the fields the assistant needs to answer or confirm an action—never return tokens, password hashes, internal stack traces, or other users' rows.

## External MCP connectors vs. an in-app mobile assistant

An external ChatGPT/Claude connector and an assistant built inside your mobile app are separate integrations with different boundaries:

- **MCP is tool connectivity, not speech or inference:** Hosting `/mcp` does not add speech-to-text, text-to-speech, or a free language model to your mobile app. External MCP hosts bring their own chat UI and model subscription and call your tools over HTTPS.
- **On-device speech + deterministic commands (no model API cost):** For voice capture or quick commands inside the mobile app, use OS speech recognition on the device paired with deterministic command parsing or direct calls to your GoFastr HTTPS endpoints. No model API call is required when the intent maps directly to known app actions.
- **Hosted model API inside the mobile app (provider billing):** If the mobile app needs free-form LLM reasoning inside its own UI, call the model provider from a protected GoFastr backend endpoint—never embed provider API keys in the iOS/Android binary. Route the request through your backend's auth, per-user rate limits ([Rate limiting](rate-limit.md)), and quota checks so keys stay server-side and spend stays bounded.

## Common mistakes

- **Trying to run an MCP server on the phone:** Mobile NAT, changing IPs, and OS background limits break inbound connections from ChatGPT or Claude. Keep the phone a regular client and host `/mcp` on your deployed GoFastr backend.
- **Confusing MCP with an in-app voice assistant or free LLM:** MCP exposes your backend's tools to an external MCP client; it does not provide speech recognition or model inference inside your mobile app.
- **Shipping LLM provider keys inside the mobile binary:** Any secret bundled into an iOS or Android app can be extracted. Call model APIs through your authenticated GoFastr backend with per-user rate limiting.
- **Accepting `user_id` in tool arguments or trusting `mcp.RequestMeta`:** Always derive the acting user from `auth.GetCurrentUser(ctx)` and enforce `Scope.OwnerField` on entities.
- **Exposing overly broad tools or omitting annotations:** Register narrow actions with explicit `mcp.WithAnnotations` and `mcp.WithToolGate` instead of exposing raw admin endpoints to external connectors.
- **Checking auth inline inside a tool handler instead of `mcp.WithToolGate` or `mcp.Gated`:** Bare handler-body checks only run on `tools/call` and leave the tool's schema visible in `tools/list` and `list_changed` notifications; use `mcp.WithToolGate` (or wrap the handler with `mcp.Gated`) to hide restricted tools from discovery and notifications too.
