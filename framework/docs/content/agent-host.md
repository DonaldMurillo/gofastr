# Agent host (MCP Apps)

The agent-host surface is what a chat host (Claude, ChatGPT) talks to when it renders your app's MCP App widget: the `/mcp` endpoint, `ui://` widget resources, and the inline widget client script.

> Note: "widget" here means a chat-host MCP App. For interactive islands inside your own app's web pages, see [Widget builder](widgets.md).

## Three settled rules

1. **One binary, one role:** the agent surface runs in-process on `/mcp` or standalone via `GOFASTR_ROLE=agent` (`framework.WithRole(framework.RoleAgent)`), sharing the same entities, tools, and auth as your web server.
2. **The chat host owns the styling:** do not ship your app's brand CSS or design-system stylesheet into a chat widget. `mcp.WidgetDocument` emits clean structure and reads the host's theme signals (`HostContext`).
3. **All behavior re-enters through `/mcp`:** every interactive action calls an MCP tool so auth, owner scoping, and rate limits apply identically — no side-channel widget APIs and no server-side widget state.

## What `RoleAgent` serves

`GOFASTR_ROLE=agent` exposes only `/mcp`, `/a2a` (when `WithA2A` is configured), `/healthz`, and `/readyz`. Entity CRUD routes, browser pages, admin, OpenAPI, and background workers stay off — ideal when exposing agent traffic behind a dedicated tunnel or load balancer (see [Horizontal scaling](scaling.md)).

## Authoring a widget

Use `mcp.WidgetDocument` so the widget client (`window.__gofastrMcpApp`) is inlined automatically. Chat hosts render widgets in a sandboxed iframe on the host's origin, so a `<script src>` link would resolve against the host and silently fail.

<!-- gofastr:compile
import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

var studioTool = func(context.Context, map[string]any) (any, error) { return "ok", nil }
-->
```go
import (
	"log"

	"github.com/DonaldMurillo/gofastr/framework"
)

doc := mcp.WidgetDocument{
	Title:  "Studio",
	Body:   `<p id="status">idle</p>`,
	Script: `var app = window.__gofastrMcpApp; app.connect({});`,
}
html, err := doc.HTML()
if err != nil {
	log.Fatal(err)
}
fwApp := framework.NewApp(
	framework.WithMCP(), // mounts /mcp; required to publish MCP App widgets
	framework.WithMCPApp(mcp.AppConfig{
		Name:        "studio",
		Description: "Open the studio widget.",
		InputSchema: map[string]any{"type": "object"},
		Handler:     studioTool,
		ResourceURI: "ui://myapp/studio.html",
		HTML:        html,
		CSP:         mcp.AppCSP{ConnectDomains: []string{"https://api.example.com"}},
	}),
)
_ = fwApp
```

`Title`, `Lang`, and `RootID` are HTML-escaped; `Body` and `Script` pass verbatim, except `HTML()` rejects `</script` or `<!--` inside `Script` (escape as `"<\/script>"` inside a raw Go backtick string).

## Following the host's theme

On `connect()` and `ui/notifications/host-context-changed`, the inlined widget client automatically applies `hostContext.theme` (`data-theme` + `color-scheme`), `hostContext.styles.variables` (CSS custom properties on `:root`), and `hostContext.styles.css.fonts`. Write your widget CSS against those standard variables with `light-dark()` fallbacks so it fits naturally into light and dark chat hosts.

## OpenAI extension metadata

The optional `core/mcp/openai` package builds metadata for OpenAI's MCP Extensions on top of the standard MCP Apps registration. It has no runtime or SDK dependency. Use `openai.Entrypoints(openai.Global(), openai.Thread())` to construct `mcp.AppConfig.ToolMeta`; check the returned error before registering. Global and thread entrypoint handlers must accept empty arguments. `openai.File(".json")` declares a file entrypoint; only use it with a handler that accepts the upstream file input schema. File URIs are host-owned and must not be interpreted as server filesystem paths. Each entrypoint type may appear at most once.

Use `openai.DisplayMetadata([]openai.DisplayMode{openai.Inline, openai.Fullscreen}, openai.Inline)` to construct resource metadata for `mcp.WithResourceMeta` when registering a UI resource directly. Pass this result as `mcp.AppConfig.ResourceMeta` when using `WithMCPApp`; CSP and permissions remain dedicated fields. Display mode metadata belongs on the resource content, not the tool. The helpers validate declarations, not host compatibility or plugin installation. See the [upstream specification](https://github.com/openai/mcp-extensions/blob/main/docs/spec.md) and the `examples/extension-lab` probe.

`openai.BridgeJS()` is an optional vanilla-JavaScript adapter. Concatenate it before the application script passed to `WidgetDocument`. After connecting, construct it with `window.__gofastrOpenAI(app, handshake)`. It offers capability-aware text drafts (never automatically submits), labeled text context and app-relative deep-link state. Unsupported capabilities reject rather than falling back to a potentially sending operation. Invoke draft and context actions only on explicit user interaction.

## Common mistakes

- **Loading the widget client with `<script src>`:** fails silently inside the chat host's sandboxed iframe. Always use `mcp.WidgetDocument` or inline `mcp.WidgetClientJS()`.
- **Shipping your app's brand palette into a chat widget:** breaks dark-mode chat hosts. Consume the host's `HostContext` CSS variables with fallbacks.
- **Adding a bespoke HTTP endpoint "just for the widget":** bypasses `/mcp` gating, auth, and owner scoping. Route all widget actions through MCP tools.
- **Storing widget session state in server RAM:** keep every `tools/call` stateless so it works across replicas.

### Native settings and composer mentions

`openai.RegisterSettings(server, openai.SettingsConfig{...})` advertises native settings and installs read/update tools with input/output schemas and mandatory per-caller gates. Declare primitive fields using `openai.Setting` (boolean, string, number or integer, plus string enums). The read callback returns all effective values; the update callback applies the validated patch atomically and returns all effective values. Store settings in the application's own caller-scoped durable storage, never in widget state or a global shared map. The adapter currently exposes the primitive schema subset, not optional layout groups, numeric bounds, or pattern constraints. Enforce additional business constraints in the update callback before writing.

`openai.RegisterMentions(server, openai.MentionsConfig{...})` advertises a read-only app-visible typeahead tool. Its search callback returns bounded `openai.Mention` resource links; the application must scope the search and subsequent resource access to the authenticated caller. The gates are required for registration; extension capability metadata alone is not authorization.

Both helpers install tools during server setup and refuse duplicate registration. Native UI availability depends on the host. Use ordinary MCP tools or a widget on hosts that lack the extensions.

### File entrypoints and widget WebMCP

Use `openai.FileInputSchema()` and `openai.ParseFileInput(args)` for a file-only tool with file entrypoint metadata. The name is display text and the resource URI is opaque. Do not translate it into a filesystem path or accept host paths as authorization. Compose `openai.FileBridgeJS()` after `openai.BridgeJS()` in your widget. On a file entrypoint tool-input notification create `window.__gofastrOpenAIFile(app, handshake, params.arguments)` only when the host supports the resource capability. Read text or blob via the host; save only on explicit user action after reading a writable version, with `session.save({text: value}, true)`. A conflict or size rejection invalidates the writable version: re-read and ask the user before trying again. Subscriptions use the same exact URI; unsubscribe during teardown. Never call server filesystem APIs on host resource identifiers.

On hosts exposing `document.modelContext`, call `window.__gofastrOpenAIWebMCP(app, tools)` with explicitly reviewed read-only tool definitions, each containing `name`, `description`, `inputSchema` and `readOnly: true`. The execution goes through the existing MCP tool call, not a second data route. The returned disposer aborts registrations; invoke it when the widget is torn down. Feature absence returns null, never an alternate transport. This widget adapter is independent of browser WebMCP and needs host verification before claiming desktop compatibility.

## Modern form elicitation

Tool handlers can opt into `mcp.ElicitForm` for the 2026-07-28 multi-round-trip form protocol. Use `mcp.SupportsForm(ctx, extended)` to select this path; otherwise return the normal MCP App form or an explicit unsupported result. Pass the authenticated caller identity, a stable private secret of at least 32 bytes, an object schema, and a mandatory application validator. Return the pending result unchanged; only process a terminal `accept` after validation. `decline` and `cancel` terminate without applying changes. The extended variant requires both advertised capabilities and uses an empty standard form plus the OpenAI schema metadata. Do not use forms for secrets. Request state binds tool, arguments, caller, schema and expiry but is replayable: consequential operations require application idempotency and independent authorization. Legacy server-initiated elicitation, URL-mode forms, and prompts/resources continuations are not implemented. See https://modelcontextprotocol.io/specification/2026-07-28/basic/patterns/mrtr.
