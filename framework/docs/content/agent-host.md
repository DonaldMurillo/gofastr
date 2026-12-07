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

Use `mcp.WidgetDocument` so the widget client (`window.__gofastrMcpApp`) is inlined automatically. Chat hosts render widgets in a sandboxed iframe on a different origin from the host, under a CSP that blocks every external origin `AppCSP` does not list. A relative `<script src>` resolves against the frame, not your server, and an absolute one is blocked unless `AppCSP.ResourceDomains` lists its origin and the host enforces it. Inline the script instead.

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

The optional `core/mcp/openai` package builds metadata for OpenAI's MCP Extensions on top of the standard MCP Apps registration. It has no runtime or SDK dependency. Use `openai.Entrypoints(openai.Global(), openai.Thread())` to construct `mcp.AppConfig.ToolMeta`; check the returned error before registering. Global and thread entrypoint handlers must accept empty arguments. `openai.File(".json")` declares a file entrypoint; only use it with a handler that accepts the upstream file input schema. File URIs are host-owned and must not be interpreted as server filesystem paths. Each entrypoint type may appear at most once. A file extension starts with a dot and holds no `/`, `\`, `,`, `*`, `?`, whitespace or control character, and `.TXT` repeats `.txt`. These rules are stricter than the spec, which asks only for the leading dot.

Use `openai.DisplayMetadata([]openai.DisplayMode{openai.Inline, openai.Fullscreen}, openai.Inline)` to construct resource metadata for `mcp.WithResourceMeta` when registering a UI resource directly. `WithResourceMeta` replaces the resource's whole `_meta`, so put `ui.csp` and `ui.permissions` in the same map as the display modes. With `RegisterApp` or `WithMCPApp`, pass the result as `mcp.AppConfig.ResourceMeta` instead; CSP and permissions stay in the dedicated `CSP` and `Permissions` fields, and `ResourceMeta` refuses `ui.csp`, `ui.permissions`, `openai/widgetCSP` and `openai/widgetDomain`. Display mode metadata belongs on the resource content, not the tool. The helpers validate declarations, not host compatibility or plugin installation. See the [upstream specification](https://github.com/openai/mcp-extensions/blob/main/docs/spec.md) and the `examples/extension-lab` probe.

`openai.BridgeJS()` is an optional vanilla-JavaScript adapter. Concatenate it before the application script passed to `WidgetDocument`. After connecting, construct it with `window.__gofastrOpenAI(app, handshake)`. It offers capability-aware text drafts (never automatically submits), labeled text context and app-relative deep-link state. Unsupported capabilities reject rather than falling back to a potentially sending operation. Drafts rely on the host honoring the advertised message capability and send:false; a nonconforming host could still submit the message. Use only with trusted hosts. Invoke draft and context actions only on explicit user interaction.

## Example: Extension Lab

`examples/extension-lab` is a bare `core/mcp` server with one MCP Apps widget, used to check by hand how chat hosts open it from global and thread entrypoints (`openai/ui` tool metadata). It listens only on loopback (`127.0.0.1:8089/mcp`), has no OAuth, and keeps no data on the server. Its widget carries its own `<style>` block written in the host's CSS variables with fallbacks. No chat host has been verified against it yet. Its `HOST-VERIFICATION.md` has curl checks for the lab, the host checklist and results table, and the upgrade notes. Every extension helper is opt-in: a server that calls none of them advertises no extensions and sends no new metadata.

## Common mistakes

- **Loading the widget client with `<script src>`:** fails silently inside the chat host's sandboxed iframe. Always use `mcp.WidgetDocument` or inline `mcp.WidgetClientJS()`.
- **Shipping your app's brand palette into a chat widget:** breaks dark-mode chat hosts. Consume the host's `HostContext` CSS variables with fallbacks.
- **Adding a bespoke HTTP endpoint "just for the widget":** bypasses `/mcp` gating, auth, and owner scoping. Route all widget actions through MCP tools.
- **Storing widget session state in server RAM:** keep every `tools/call` stateless so it works across replicas.

### Native settings and composer mentions

`openai.RegisterSettings(server, openai.SettingsConfig{...})` advertises native settings and installs read/update tools with input/output schemas and mandatory per-caller gates. Declare 1 to 100 fields with `openai.Setting`, each with a name and a title (boolean, string, number or integer; an enum only on a string). The read and update tools must have different names. The read callback returns all effective values; the update callback applies the validated patch atomically and returns all effective values. Store settings in the application's own caller-scoped durable storage, never in widget state or a global shared map. The adapter currently exposes the primitive schema subset, not optional layout groups, numeric bounds, or pattern constraints. Enforce additional business constraints in the update callback before writing. The update tool is visible to the model and marked destructive, so a host may ask the user before running it; it only ever changes settings the update gate allows for that caller.

`openai.RegisterMentions(server, openai.MentionsConfig{...})` advertises a read-only app-visible typeahead tool. Its search callback returns at most 100 `openai.Mention` resource links, each with an absolute URI whose scheme is not `javascript:`, `vbscript:`, `data:`, `blob:`, `file:`, `search-ms:` or `ms-*:` (custom schemes such as `cad://` are allowed, as in the spec) and a name without leading or trailing spaces; a query is at most 512 characters; the application must scope the search and subsequent resource access to the authenticated caller. The gates are required for registration; extension capability metadata alone is not authorization.

Both helpers install tools during server setup and refuse duplicate registration. Native UI availability depends on the host. Use ordinary MCP tools or a widget on hosts that lack the extensions.

### File entrypoints and widget WebMCP

Use `openai.FileInputSchema()` and `openai.ParseFileInput(args)` for a file-only tool with file entrypoint metadata. The name is display text and the resource URI is opaque. Do not translate it into a filesystem path or accept host paths as authorization. `ParseFileInput` returns an error unless the arguments are exactly `{"file": {"name", "resourceUri"}}`. The name must be 1 to 1024 bytes of valid UTF-8, must not be `.` or `..`, and must hold no `/`, `\` or control character. The URI must be at most 8192 bytes of valid UTF-8 and must start with a scheme of two or more characters, such as `host-resource:`. A `file:` URI, a local or Windows path, and any whitespace, `\`, control character or U+FEFF are refused. The spec asks only for a non-blank URI. The widget adapter applies the same rules.

A host may add `_meta["openai/resource"].path` to tool calls made from a file entrypoint widget. This package never reads it. Any MCP client can send that field, so do not open it as a file unless your server runs on the user's own machine. A widget can pass any URI to `app.readResource`. When the URI names one of your server's resources, the host forwards the read to your server, and your resource gates still decide per caller.

Compose `openai.FileBridgeJS()` after `openai.BridgeJS()` in your widget. On a file entrypoint tool-input notification create `const file = window.__gofastrOpenAIFile(app, handshake, params.arguments)` only when the host supports the resource capability. Read text or blob via the host; save only on explicit user action after reading a writable version, with `file.save({text: value}, true)`. One read or save runs at a time; a second call while one is pending fails. A conflict or size rejection invalidates the writable version: re-read and ask the user before trying again. Once the widget has called `file.onUpdated`, an update notification for the file, including one that arrives during a read or a save, also invalidates it, and that read fails; before that call, update notifications are not watched. An unknown write outcome fails. Subscriptions use the same exact URI; unsubscribe during teardown. `file.onUpdated` takes the widget client's one `notifications/resources/updated` handler, so a handler the widget registers later with `app.on` replaces it and stops invalidation; the host's `ifMatch` check still refuses a stale write. Never call server filesystem APIs on host resource identifiers.

On hosts exposing `document.modelContext`, call `window.__gofastrOpenAIWebMCP(app, tools)` with explicitly reviewed read-only tool definitions, each containing `name`, `description`, `inputSchema` and `readOnly: true`. The execution goes through the existing MCP tool call, not a second data route. The returned disposer aborts registrations; invoke it when the widget is torn down. Feature absence returns null, never an alternate transport. The list must be an array with unique names. If one tool is refused, the tools already registered are removed and the call fails. Each call passes only object arguments to `app.callTool`. The `readOnly: true` flag is your own statement: nothing checks it against the server tool's `readOnlyHint`, so list only tools you know are read-only. The adapter registers on whatever `document.modelContext` the page has, which can be the browser's own WebMCP, so verify on the host before claiming desktop support.

## Modern form elicitation

Tool handlers can opt into `mcp.ElicitForm` for the 2026-07-28 multi-round-trip form protocol. Use `mcp.SupportsForm(ctx, extended)` to select this path; otherwise return the normal MCP App form or an explicit unsupported result. A client supports forms when its request `_meta` declares `elicitation.form` or an empty `elicitation` object; without that, `ElicitForm` answers -32021 with `data.requiredCapabilities`. Requests negotiated through `initialize` never get a form.

```go
answer, pending, err := mcp.ElicitForm(ctx, mcp.FormConfig{
	Key: "details", Message: "Enter a project code",
	Schema:    schema, // {"type": "object", ...}
	Secret:    formSecret, // at least 32 bytes, the same on every replica
	Principal: userID,     // from your auth, never from the request
	Validate:  checkDetails,
})
if err != nil || pending != nil {
	return pending, err
}
```

`FormConfig` fields:

- `Key` (1 to 128 bytes) names the form in `inputRequests` and `inputResponses`; `Message` is the non-blank text shown to the user.
- `Schema` must have `"type": "object"`. The server checks an accepted answer against it with `mcp.ValidateToolArguments`, then calls `Validate`, which is required and must enforce every keyword that validator skips and every business rule.
- `Secret` signs the request state. Keep it private and stable; rotating it voids every open form.
- `Principal` is the authenticated caller, as valid UTF-8. Include both the user and the MCP client in it, for example `userID + "|" + clientID`, because the spec says a server must bind a form to the client and the user. `TTL` is how long the state lives, from 1 second to 15 minutes, 5 minutes when zero.
- `Extended` asks for the OpenAI variant. It needs both advertised capabilities and sends an empty standard form with the real schema in `_meta["openai/elicitation"]`.

An invalid configuration fails the call as an internal error. Return the pending result unchanged. Process a terminal `accept` only after validation; `decline` and `cancel` end the form without changes. An answer with the wrong shape (content on a decline or cancel, an unknown action, an accept without object content, responses over 64 KiB, or responses without a state) answers -32602. A retry that has a valid state but no answer under `Key` asks again with the same state, and keys other than `Key` are ignored.

The request state is `<expiry>.<HMAC-SHA256>` and the server keeps nothing. It binds the caller, the tool name, the arguments, and the form's key, message, schema and mode, so a state minted for one of them is refused for another, as is a tampered or expired one. It can be replayed until it expires: make consequential operations idempotent and authorize them on their own. The spec says that a server whose operation must run at most once must enforce that itself: record the request state (or the principal and the state) in your database when you act on it, and refuse a second use. A handler can ask one form per call, because the state is bound to the first key. Only the tool the client called can ask a form. A tool run from another tool's handler through `CallTool` or `CallToolFor` gets false from `SupportsForm` and -32603 from `ElicitForm`, so one answer cannot confirm several nested calls; ask the form in the outer tool and pass the answer down. Do not use forms for secrets. Legacy server-initiated elicitation, URL-mode forms, and prompts/resources continuations are not implemented. See https://modelcontextprotocol.io/specification/2026-07-28/basic/patterns/mrtr.
