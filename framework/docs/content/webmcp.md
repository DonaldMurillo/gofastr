# WebMCP (browser-native agent tools, experimental)

> **Experimental:** WebMCP tracks Chrome's WebMCP origin trial (`document.modelContext`, or `navigator.modelContext` in older builds). APIs and browser flags may change as the W3C proposal evolves.

WebMCP lets browser-based AI agents invoke structured tools exposed directly by a live web page — using the visitor's already-authenticated browser session, CSRF protection, and same-origin UI state — instead of scraping DOM pixels or clicking brittle CSS selectors.

## Wiring WebMCP (`framework/experimental/webmcp`)

Create a `webmcp.Host`, register tools with explicit HTTP middleware on `Handle`, and mount it onto your router and `UIHost`:

```go
wm := webmcp.New()
wm.Handle(fwApp.Router(), webmcp.Tool{
	Name:              "archive_ticket",
	Description:       "Archive a support ticket",
	Method:            "POST",
	Path:              "/api/tickets/archive",
	ConsequentialHint: true,
}, requireSupportMiddleware(archiveTicketHandler))

wm.Mount(fwApp.Router(), host) // host (*uihost.UIHost) registers the bridge script on every full-page render
```

- `Host.Handle` registers the tool metadata and HTTP route, but it does **not** install auth, CSRF, or RBAC middleware for you—wrap handlers explicitly, or pass `webmcp.WithHTTPMiddleware(auth)` to `Handle`.
- `Host.Register(tool)` declares a tool for a route you already mounted yourself. Both return an error naming the field they refuse, and both refuse after `Mount`.
- Group related tools with `wm.Group(name, webmcp.WithDescription(...), webmcp.WithPreferredFirst(tool))`. `Group.Register` and `Group.Handle` are `Host.Register` and `Host.Handle` with the tool tagged into the group.
- `webmcp.WithInstructions(text)` on `webmcp.New` adds a `get_app_instructions` tool that returns your cross-tool workflow text.
- `webmcp.WithObserver(fn)` on `webmcp.New` receives a `webmcp.ToolEvent` (phase, name, method, path, status, duration, error class, invocation ID) on refused tool declarations (`webmcp.PhaseRegister`) and on `X-Gofastr-WebMCP`-marked invocations of routes wired through `Host.Handle` (routes declared only with `Host.Register` and unmarked requests are not observed). It runs inline: it must not panic or call back into the `Host`.

When the tools exist only for signed-in users, gate the bridge script and manifest like the endpoints, with `Mount` options:

```go
wm.Mount(fwApp.Router(), host,
	webmcp.WithDocumentScope(func(path string) bool { return strings.HasPrefix(path, "/app/") }),
	webmcp.WithAssetAuthorization(requireSession),
	webmcp.WithPrivateAssets(),
)
```

- `webmcp.WithDocumentScope(include)` ships the bridge only on pages whose route pattern `include` accepts; navigating across that edge is a full page load.
- `webmcp.WithAssetAuthorization(mw...)` wraps the script, manifest and instructions routes with your middleware and makes them private.
- `webmcp.WithPrivateAssets()` serves the assets with `Cache-Control: private, no-store`, so a shared cache never hands one user's tool list to another.
- `Host.Mount(router, host)` serves the manifest/bridge and registers the bridge script on every full-page render through `UIHost` (doing nothing on browsers with neither `document.modelContext` nor `navigator.modelContext`, unless mounted with `WithPolyfill`).
- On a static export the bridge registers no tools, since there is no server to answer a call.

## Security model

Every WebMCP call runs inside the user's browser session and re-enters the GoFastr server through the registered HTTP route:
- **Enforce auth & RBAC on the server:** `Host.Handle` does not add authorization for you—wrap every tool route with session auth, CSRF, owner/tenant scoping, and RBAC checks.
- **Hints are advisory only:** `ConsequentialHint`, `ReadOnlyHint`, and `UntrustedContentHint` are forwarded to the browser/agent as advisory annotations; they are **not** server-enforced confirmation gates. Always enforce permissions and safety checks server-side regardless of hints.
- **Explicit allowlist:** only tools explicitly declared on the `Host` are exposed to the browser's `modelContext`.
- **Never trust page-side tool arguments:** validate types, bounds, and permissions on the server just like any HTTP form or API request.

## WebMCP vs. server `/mcp`

- **Use server `/mcp`** ([MCP](mcp.md)) for CLI/IDE coding agents, server-to-server automation, and headless clients calling your app with bearer tokens or stdio. It is wired with the `framework.WithMCP*` options and authenticates with tokens.
- **Use WebMCP** when an in-browser assistant is acting on behalf of a logged-in user already viewing a rendered page. A tool call is a same-origin `fetch` from that page: it carries the user's session cookie, and the bridge sends the page's CSRF token (`meta[name="csrf-token"]`) as `X-CSRF-Token` on unsafe methods, so your normal session and CSRF middleware apply. The two are separate: a tool declared on a `webmcp.Host` is not an `/mcp` tool, and the reverse.

## Common mistakes

- **Assuming WebMCP works in every browser today:** it is progressive enhancement behind a feature check for `modelContext`. Always keep your normal SSR forms and links working without it.
- **Skipping server-side permission checks on `Host.Handle`:** browser agents can be prompt-injected by untrusted page content, and `Host.Handle` installs no auth or RBAC automatically.
- **Treating `ConsequentialHint: true` as an enforced server gate:** hints are advisory to the browser/agent; enforce destructive permissions and server-side checks unconditionally.
- **Treating WebMCP as a replacement for `/mcp`:** external agents (Claude Code, Codex, CI bots) talk to `/mcp`, not a browser tab.
