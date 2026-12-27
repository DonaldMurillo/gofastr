# MCP server

`core/mcp` is GoFastr's Model Context Protocol (JSON-RPC 2.0) server. It manages tools, resources, resource templates, prompts, per-caller authorization gates, and both stdio and Streamable HTTP/SSE transports.

A `framework.App` creates one at `app.MCP` and mounts it at `/mcp` via `framework.WithMCP()`. Framework options (`WithMCPIntrospection`, `WithLiveAdminIntrospection` — which registers the production opt-in, admin-gated, read-only `admin_introspect` tool, never dev-implied — `WithMCPControl`, `WithMCPApp`, `WithMCPInstructions`, `WithMCPTools(mcptools.Register)`) are covered in [Agent-readiness](agent-ready.md), and the mobile-client + hosted `/mcp` backend architecture is in [Mobile apps with a hosted MCP backend](mobile-mcp-backend.md); this page is the `core/mcp` reference.

Used standalone without `framework.App`:

<!-- gofastr:compile
import (
	"context"
	"os"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)
var ctx context.Context
-->
```go
srv := mcp.NewServer()
srv.SetServerInfo("acme-agent", "1.2.3") // defaults: "GoFastr MCP", "1.0.0"
srv.ServeStdio(ctx, os.Stdin, os.Stdout)  // or mount srv as an http.Handler
```

Call `SetServerName(name)` to override only the name, `SetInstructions(text)` (or `framework.WithMCPInstructions(text)`) to populate `initialize.instructions`, and `ServerInfo()` / `Instructions()` to read them back.

## Supported JSON-RPC methods & protocol versions

`Server.HandleRequest` handles `server/discover`, `initialize`, `ping`, `tools/list`, `tools/call`, `resources/list`, `resources/read`, `resources/templates/list`, `resources/subscribe`, `resources/unsubscribe`, `prompts/list`, and `prompts/get`.

- **Protocol versions:** The server is dual-era. It speaks `2026-07-28` (`mcp.LatestProtocolVersion`), where every request names its own version and there is no handshake, and the handshake revisions `2025-11-25` (`mcp.LatestHandshakeVersion`), `2025-06-18` and `2025-03-26` (`mcp.HandshakeProtocolVersions()`). `mcp.SupportedProtocolVersions()` lists all four, newest first. See [Per-request protocol (2026-07-28)](#per-request-protocol-2026-07-28).
- **Handshake negotiation:** `initialize` answers the client's version when it is a handshake revision, and `2025-11-25` for any other, missing or unknown version, including `2026-07-28`. JSON-RPC batches return `-32600` (`ErrInvalidRequest`).
- **`MCP-Protocol-Version` header:** On the HTTP transports (`ServeHTTP` and both `ServeSSE` methods), a handshake-era request whose `MCP-Protocol-Version` header (`mcp.ProtocolVersionHeader`) names a revision `initialize` does not negotiate, or that repeats the header, is answered `400` with `-32600` and `error.data` of `{"supported": [...], "requested": "..."}`. An absent header is served, as the spec allows for clients older than `2025-06-18`; `initialize` is exempt from `VersionHeaderError` for handshake revisions, whereas under `MCP-Protocol-Version: 2026-07-28` an `initialize` request without `_meta` is refused (`400` / `-32020`).
- **Shared protocol helpers:** `mcp.NegotiateProtocolVersion(params)` is the revision `initialize` answers, `mcp.VersionHeaderError(values, method)` the `-32600` refusal of an `MCP-Protocol-Version` header (nil when there is none or the method is `initialize`), `mcp.DecodeEnvelope(raw, dst)` the strict envelope decode, numbers kept exact (`-32700` for bytes that are not JSON, `-32600` for a duplicate, case-folded or unknown key at any depth), `mcp.DecodeRequest(raw, &req)` that decode plus the notification check every transport runs (a message with no `id` key needs `jsonrpc` 2.0 and a method), `mcp.HTTPHeaderRefusal(header, req, notification)` the 400 answer `ServeHTTP` and `ServeSSE`'s POST give a message's MCP headers (the `VersionHeaderError` refusal, or `-32020` for a per-request revision header that the request's `_meta` does not declare or a modern request whose headers disagree with its body), `mcp.EnvelopeRefusal(req)` the `-32600` that `HandleRequest` gives an id that is not a string, a number or null or a `jsonrpc` other than 2.0 (and `-32602` for `params` holding a duplicate or case-folded key), `mcp.MarshalJSONRPCLine(msg, id, fallbackMsg)` the newline-terminated JSON-RPC encoder with `-32603` internal-error fallback when marshaling fails, and `mcp.ToolNotFound(name)` the `-32602` unknown-tool answer. The harness control-plane MCP server calls the same functions in the same order, so both servers answer these cases alike.
- **Exported error codes:** `ErrParse` (-32700), `ErrInvalidRequest` (-32600), `ErrMethodNotFound` (-32601), `ErrInvalidParams` (-32602), `ErrInternalError` (-32603), `ErrResourceNotFound` (-32002), and the 2026-07-28 codes `ErrHeaderMismatch` (-32020), `ErrMissingRequiredClientCapability` (-32021), `ErrUnsupportedProtocolVersion` (-32022), and `ErrTooManyStreams` (-32000) for a `subscriptions/listen` refused at its seat cap, carried on `*RPCError`.
- **Not-found answers:** an unknown tool, or one a gate hides, answers `-32602` (`ErrInvalidParams`) with `tool "<name>" not found`; an unknown or hidden resource answers `-32002` (`ErrResourceNotFound`); an unknown or hidden prompt answers `-32602`. Only an unknown method answers `-32601`.
- **Server details:** `SetServerDetails(mcp.ServerDetails{Title, Description, WebsiteURL, Icons})` fills the optional `serverInfo` fields. It returns an error and changes nothing when `WebsiteURL` is not `https` or an icon is invalid.
- **Icons:** `WithToolIcons`, `WithResourceIcons`, `WithResourceTemplateIcons` and `WithPromptIcons` take `mcp.Icon{Src, MimeType, Sizes, Theme}` values and list them as `icons`. `Src` must be an `https` URL or a `data:` URI and `Theme` must be empty, `light` or `dark`; any other value panics at registration.
- **Capabilities:** `initialize` advertises `tools` always, `resources` (with `subscribe: true`) once any resource or template is registered, and `prompts` once any prompt is registered—all with `listChanged: true`.

## Per-request protocol (2026-07-28)

A request whose `params._meta` carries `io.modelcontextprotocol/protocolVersion` (`mcp.MetaProtocolVersion`) is a modern request. It is served without `initialize`, on stdio and HTTP alike, beside handshake clients on the same endpoint:

```json
{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{
  "io.modelcontextprotocol/protocolVersion":"2026-07-28",
  "io.modelcontextprotocol/clientCapabilities":{}}}}
```

- **Version check:** a version other than `2026-07-28` answers `-32022` with `error.data` of `{"supported": [...], "requested": "..."}`. `supported` lists only the per-request revisions, so a client retrying from it cannot loop. A handshake revision such as `2025-11-25` is refused with a message saying it is negotiated with `initialize`. A non-string version answers `-32602`.
- **`server/discover`:** answers `supportedVersions`, the capabilities (`tools` always, `resources` and `prompts` once registered, with `listChanged` and resource `subscribe` only on `ServeSSE`, the transport that serves `subscriptions/listen`), `instructions` when set, and the result fields below. It answers with or without `_meta`, so a stdio client can probe with it, and it stays open under `SetGate`, like `initialize`.
- **Result fields:** every successful result carries `resultType: "complete"` (`"input_required"` when a tool asks for a form with [`mcp.ElicitForm`](agent-host.md)) and `_meta["io.modelcontextprotocol/serverInfo"]`. The results of `server/discover`, `tools/list`, `prompts/list`, `resources/list`, `resources/templates/list` and `resources/read` also carry `ttlMs: 0` and `cacheScope: "private"`, because gates make listings vary per caller.
- **Removed methods:** `initialize`, `ping`, `resources/subscribe` and `resources/unsubscribe` answer `-32601` to a modern request. An unknown resource answers `-32602` instead of `-32002`.
- **HTTP headers:** a modern POST must carry one `MCP-Protocol-Version` equal to its `_meta` version and one `Mcp-Method` (`mcp.MethodHeader`) equal to its method. A `tools/call`, `resources/read` or `prompts/get` must also carry one `Mcp-Name` (`mcp.NameHeader`) equal to `params.name` or `params.uri`, either plain or as `=?base64?<base64>?=`. A missing, repeated, mismatched or non-ASCII header answers `400` with `-32020`, as does a request without `_meta` sent under a `2026-07-28` header (except `server/discover`).
- **Notifications:** a notification POST under a `2026-07-28` header answers `202`, because that revision defines no header rules for notification POSTs.
- **HTTP status:** `-32020`, `-32021` and `-32022` answer `400` (`-32021`, `ErrMissingRequiredClientCapability`, answers a client that did not declare the form capability a tool needs), and a modern `-32601` answers `404` so a client can tell an unknown method from a server with no MCP endpoint. Every other answer, including handshake-era `-32601`, stays `200`. A `400` or `404` is always a JSON body, even for a request whose `Accept` names only `text/event-stream`. A `GET` under a `2026-07-28` header answers `405`, because that revision has no GET stream.
- **`subscriptions/listen`:** on `ServeSSE` (what `framework.WithMCP()` mounts), a modern `subscriptions/listen` POST answers a long-lived event stream. The request's `params.notifications` filter takes `toolsListChanged`, `promptsListChanged` and `resourcesListChanged` booleans and a `resourceSubscriptions` list of up to 256 URIs, each up to 2048 bytes. The first event is `notifications/subscriptions/acknowledged`, carrying the honored filter. After that, the stream carries only the notification types and URIs the filter asked for. Every message carries `_meta["io.modelcontextprotocol/subscriptionId"]` (`mcp.MetaSubscriptionID`) set to the request's id. The server-wide gate and each resource's gate apply as on the legacy GET stream, and both share the same per-caller seat limits. The URIs are counted apart from `resources/subscribe`, so a legacy `resources/unsubscribe` cannot release them, but its limits apply to both kinds together: 1024 distinct URIs server-wide, and 256 distinct URIs per caller. Notifications the filter does not ask for never enter the stream's buffer. Closing the stream ends the subscription and releases its URIs. When the server ends the stream itself (an evicted seat, a dropped slow stream, a revoked principal), it first sends the `subscriptions/listen` result, `resultType: "complete"` with the subscription id. A caller at its stream cap gets `429` with a JSON-RPC error, `-32000` (`mcp.ErrTooManyStreams`). A malformed filter or a refusing gate answers a JSON-RPC error instead of a stream. `ServeHTTP` and stdio answer `-32601`, because they hold no streams.
- **Not yet served:** the tasks extension, and `subscriptions/listen` on stdio.

## Tools

<!-- gofastr:compile
import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)
-->
```go
srv := mcp.NewServer()
srv.RegisterTool(
	"orders_refund",
	"Refund an order by id",
	map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":     map[string]any{"type": "string"},
			"reason": map[string]any{"type": "string"},
		},
		"required": []string{"id"},
	},
	func(ctx context.Context, params map[string]any) (any, error) {
		id, _ := params["id"].(string)
		return mcp.ToolResult{
			Structured: map[string]any{"id": id, "refunded": true},
			Content:    []mcp.Content{mcp.TextContent("refund issued for " + id)},
		}, nil
	},
	mcp.WithOutputSchema(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":       map[string]any{"type": "string"},
			"refunded": map[string]any{"type": "boolean"},
		},
	}),
)
```

- **Schema enforcement:** `tools/call` and `CallTool` validate `arguments` against `inputSchema` (`type`, `required`, `enum`, `items`, `additionalProperties`) before calling your handler; opt out with `WithLaxArgs()`. On the wire, arguments that fail the schema are answered as a tool execution error (`isError: true` with the reason as text), so the model can correct them and retry; `CallTool` and `CallToolFor` still return an `*RPCError` with `-32602`. Only the call's own schema check answers `isError`: a handler that returns the refusal of a nested `CallTool` answers `tools/call` with that `-32602` as a JSON-RPC error, so the model is never told its own arguments were wrong. Omitted `arguments` reach the handler as a nil map; `"arguments": null`, or any value that is not an object, answers `-32602` before the tool is looked up. Integers past ±2^53 arrive as `json.Number` so IDs aren't rounded.
- **Validating your own values:** `mcp.ValidateToolArguments(schema, value)` runs the same check on a decoded JSON object, such as a callback's result before you return it. Use `map[string]any` for objects and `[]any` for arrays, including nested containers; normalize typed Go containers to that representation first. It covers only the keywords listed above. `maxLength`, `maxItems`, `minProperties`, `minimum`, `pattern` and the rest of JSON Schema pass unchecked, both here and in `tools/call`, so a schema that advertises them needs a matching check in your handler.
- **Return values:** `mcp.ToolResult` (explicit content blocks and/or `Structured`, plus `IsError: true` for model-visible tool errors), `mcp.ImageResult`, `mcp.Content` / `[]mcp.Content` (`TextContent`, `ImageContent`, `AudioContent`, `ResourceContent`), `string`, or any JSON-marshalable value.
- **Errors:** `*RPCError` passes through verbatim; 4xx `*handler.Error` becomes `-32602` with `code`, `reason`, and `fields` in `data`; plain errors, 5xx errors, and panics are logged server-side and answered with a generic `"internal tool error"`.
- **Options:** `WithOutputSchema(schema)`, `WithToolMeta(meta)`, `WithToolGate(gate)`, `WithLaxArgs()`, `WithAnnotations(a)`.
- **Entity CRUD tools:** Entity list tools advertise `Pagination.MaxListLimit` (capped at 1000, default 100); entity create/update schemas omit server-controlled owner and tenant columns.
- **In-process helpers:** `CallTool(ctx, name, params)` runs per-tool gates only; `CallToolFor(ctx, name, params)` also runs the server-wide gate (`SetGate`); `ListToolsFor(ctx)` applies all gates (never expose raw `ListTools()` to remote callers); `HasTool(name)` checks registration; `UnregisterTool(name)` withdraws a tool.

### Tool annotations

`mcp.Annotations` supplies behavioral hints clients (and directory reviews like ChatGPT's) use to decide whether to prompt before calling a tool. Fields are `*bool` (`mcp.Bool(true)` / `mcp.Bool(false)`) so unset hints are omitted rather than sent as `false`:

<!-- gofastr:compile
import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)
var srv *mcp.Server
var handler func(context.Context, map[string]any) (any, error)
-->
```go
srv.RegisterTool("generate_barcode", "Generate a barcode image",
	map[string]any{"type": "object"}, handler,
	mcp.WithAnnotations(mcp.Annotations{
		Title:           "Generate a barcode",
		ReadOnlyHint:    mcp.Bool(true),
		DestructiveHint: mcp.Bool(false),
		IdempotentHint:  mcp.Bool(true),
		OpenWorldHint:   mcp.Bool(false),
	}))
```

- `SetAnnotationWarnings(true)` (enabled automatically in `gofastr dev`) warns once per non-dev-implied tool missing `readOnlyHint`, `destructiveHint`, or `openWorldHint`.
- Generated entity item tools (`_get`, `_update`, `_delete`, transitions) take the record key as `id`. A composite key takes one argument per key column, named by its wire name, and so does a single key column other than `id` when another field is called `id`, so `_update` can still write that field.
- **Arguments are named by column, answers by JSON key.** `jobs_create` takes `customer_id`; the row it returns has `customerId`. A field with a `WireName` uses that name in both. The tool's `inputSchema` in `tools/list` holds the argument names.
- A call the entity's route refuses returns a JSON-RPC error with the code `-32603` for every error status, `4xx` included. Its message holds the HTTP status and body: `entity mcp request failed: status 403: {...}`. Read the status there to tell a refused request from a server error.
- Generated entity CRUD tools set annotations automatically: `_list`/`_get` are read-only + idempotent; `_create` is non-destructive; `_update`/`_delete` are destructive + idempotent; state transitions are destructive + non-idempotent. Set custom endpoint hints via `entity.Endpoint.MCPAnnotations` and app hints via `AppConfig.Annotations`.

### Request `_meta`

Read client-supplied `tools/call` `_meta` (such as `openai/locale` or `openai/subject`, capped at 64 KiB) with `mcp.RequestMeta(ctx)` (or inject in tests via `mcp.ContextWithRequestMeta`):

<!-- gofastr:compile
import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)
-->
```go
handler := func(ctx context.Context, params map[string]any) (any, error) {
	locale := "en"
	if meta := mcp.RequestMeta(ctx); meta != nil {
		if l, ok := meta["openai/locale"].(string); ok {
			locale = l
		}
	}
	return "reply in " + locale, nil
}
_ = handler
```

**Treat `_meta` as unauthenticated input.** Use it for locale or rate-limit sharding, never for identity or authorization—read authenticated users from your auth middleware.

## Resources, templates & prompts

### Resources

<!-- gofastr:compile
import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)
-->
```go
srv := mcp.NewServer()
srv.RegisterResource(
	"docs://api/quickstart",
	"API quickstart",
	"text/markdown",
	func(ctx context.Context) (mcp.ResourceContents, error) {
		return mcp.ResourceContents{Text: "# Quickstart\n\nPOST /api/orders …"}, nil
	},
	mcp.WithResourceDescription("The five-minute tour"),
)
```

Options: `WithResourceDescription`, `WithResourceMeta`, and `WithResourceGate` (hides from `resources/list`, blocks `resources/read`, and suppresses `notifications/resources/updated`):

<!-- gofastr:compile
import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/mcp"
)
-->
```go
srv := mcp.NewServer()
srv.RegisterResource(
	"app://invoices.csv", "Invoices export", "text/csv",
	func(ctx context.Context) (mcp.ResourceContents, error) {
		return mcp.ResourceContents{Text: "id,amount\n1,49.00"}, nil
	},
	mcp.WithResourceGate(auth.MCPRole("accounting")),
)
```

### Resource templates

Advertise RFC 6570 URI patterns (client expands them; concrete URIs must still be registered for `resources/read`):

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core/mcp"
-->
```go
srv := mcp.NewServer()
srv.RegisterResourceTemplate(
	"help://docs/{topic}",
	"Framework doc by topic",
	"text/markdown",
	mcp.WithResourceTemplateDescription("Expand {topic} to a doc slug, then resources/read it"),
)
```

Options: `WithResourceTemplateDescription`, `WithResourceTemplateMeta`, `WithResourceTemplateGate`.

### Prompts

<!-- gofastr:compile
import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)
-->
```go
srv := mcp.NewServer()
srv.RegisterPrompt(
	"release_notes",
	func(ctx context.Context, args map[string]string) ([]mcp.PromptMessage, error) {
		return []mcp.PromptMessage{{
			Role:    "user",
			Content: mcp.TextContent("Draft release notes for version " + args["version"] + "."),
		}}, nil
	},
	mcp.WithPromptDescription("Draft release notes for a version"),
	mcp.WithPromptArguments(
		mcp.PromptArgument{Name: "version", Description: "e.g. 1.4.2", Required: true},
		mcp.PromptArgument{Name: "tone", Description: "blog post or changelog entry"},
	),
)
```

Required prompt arguments (and string types) are validated before your handler runs. Options: `WithPromptDescription`, `WithPromptArguments`, `WithPromptGate`.

## Gating

A gate is `func(ctx context.Context) error` (nil gates panic at registration). Gated items are hidden from list methods, excluded from pagination offsets, and answered identically to "not found" on direct access (wrap an error in `mcp.ShowRefusal(err)` to surface a custom message to the caller):

<!-- gofastr:compile
import (
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/mcp"
)

var srv *mcp.Server
var inputSchema map[string]any
var shipHandler mcp.ToolHandler
var postmortemHandler mcp.PromptHandler
-->
```go
srv.RegisterTool("orders_ship", "Ship a pending order", inputSchema, shipHandler,
	mcp.WithToolGate(auth.MCPRole("support", "admin")))

srv.RegisterPrompt("incident_postmortem", postmortemHandler,
	mcp.WithPromptGate(auth.MCPRole("oncall")))

srv.RegisterResourceTemplate("help://docs/{topic}", "Internal doc by topic", "text/markdown",
	mcp.WithResourceTemplateGate(auth.MCPUser()))

// Whole endpoint private (initialize, ping, and server/discover stay open):
srv.SetGate(auth.MCPUser())
```

Prefer `WithToolGate` as the idiomatic registration option for gating tools; `mcp.Gated(gate, handler)` is also composed into the tool's listing gate at registration, so refused callers cannot see `Gated` tools in `tools/list`, `ListToolsFor`, or `list_changed` notifications either (bare inline auth checks written inside a raw handler body still run only at `tools/call` and leave the tool listed). To show a restricted tool on purpose, leave it ungated and check permission inside its handler: everyone then sees its name, description and `inputSchema`. When wrapping an already-gated `ToolHandler`, use `mcp.Decorate(h, wrap)` so gates stay outermost before argument validation. Inside a gate, call `mcp.IsListingCheck(ctx)` to detect explicit listing checks (`tools/list`, `ListToolsFor`, `resources/list`, `resources/templates/list`, `prompts/list`) and `mcp.IsNotificationCheck(ctx)` to detect SSE notification fanout checks (`list_changed`, `updated`), both returning `false` on direct invocations (`tools/call`, `resources/read`, `prompts/get`).

## Server-initiated notifications & pagination

### SSE notifications

`ServeSSE` streams `notifications/tools/list_changed`, `notifications/resources/list_changed`, `notifications/prompts/list_changed`, and `notifications/resources/updated` over `GET /mcp` (`Accept: text/event-stream`):

<!-- gofastr:compile
import (
	"github.com/DonaldMurillo/gofastr/core/mcp"
)

var srv *mcp.Server
-->
```go
srv.NotifyResourceUpdated("docs://api/quickstart")
```

- Call `NotifyToolsListChanged()`, `NotifyPromptsListChanged()`, or `NotifyResourcesListChanged()` manually when caller permissions change without a registration.
- Notifications respect both `SetGate` and per-item gates, re-checking caller principals every delivery and every 15s keep-alive (`handler.RecheckPrincipal`).
- Bounds: 16 buffered notifications per stream (slow clients are dropped), 16 concurrent streams per caller (`SetSSESeatCap`, `SetSSESeatOverflow(mcp.SeatOverflowEvictOldest)`), 1024 total streams (`SetSSEStreamLimit`), and per-process subscription caps. Anonymous callers are keyed by peer IP via `internal/clientip` — grouping IPv6 peers by `/64` prefix and honoring `X-Forwarded-For` only from `AppConfig.TrustedProxies`. Notifications are process-local (and no-ops on stdio).

### Pagination

List methods return up to 100 items per page with an opaque, per-process HMAC-signed `nextCursor` (omitted when all results fit on one page):

<!-- gofastr:compile
import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
)
-->
```go
cursor := ""
for {
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
		"params": map[string]any{"cursor": cursor},
	})
	resp, err := http.Post("http://localhost:8080/mcp", "application/json", bytes.NewReader(body))
	if err != nil {
		return
	}
	var out struct {
		Result struct {
			Tools      []map[string]any `json:"tools"`
			NextCursor string           `json:"nextCursor"`
		} `json:"result"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	for _, t := range out.Result.Tools {
		fmt.Println(t["name"])
	}
	if out.Result.NextCursor == "" {
		break
	}
	cursor = out.Result.NextCursor
}
```

Cursors are scoped to their list method and signing key. With an app secret (`GOFASTR_SECRET` or `WithSecret`) the framework derives the key from it, so a cursor works on every replica and after a restart. Without one each process picks a random key, and a cursor sent to another replica or after a restart returns `"invalid cursor"`, so the client starts again from page 1. A server used without the framework takes a key from `Server.SetCursorSecret`. Previous secrets are not accepted for cursors: after a rotation a client starts again from page 1.

## Transports & origin security

- **`ServeHTTP`:** `POST` `application/json` (1 MiB cap, strict JSON keys). Notifications (no `id`) return `202 Accepted` with no body.
- **`ServeSSE(path)`:** `POST` JSON-RPC + `GET` SSE notification stream (checks `SetGate` and origin/Host on both).
- **`ServeStdio(ctx, in, out)`:** Line-delimited JSON-RPC (1 MiB line cap, panic recovery, silent on notifications).
- **Origin & DNS-rebinding guards:** Browser `Origin` must be same-origin unless allowed via `SetAllowedOrigins`. Pin local hosts with `SetAllowedHosts` or `SetRequireLoopbackHost(true)` (automatic in `gofastr dev`).
- **Context helpers:** `WithRequest` / `RequestFromContext` expose the inbound `*http.Request` (used by CRUD tools to forward auth headers and `Host`); `StreamSSE(w, event, data)` writes a single SSE event safely.

## Dev server tools

Under `gofastr dev`, an app registers more tools. They exist only there: a deployed app does not register them, and a non-loopback bind withdraws them, unless `GOFASTR_DEV_MCP_EXPOSE=1` keeps the dev tools there.

- **For every client of `/mcp`, read-only:** `dev_status`, `app_pages`, `app_entities`, `app_find_route`. This `dev_status` leaves out what the app printed.
- **For `gofastr dev mcp` only,** which proves that it has the loop's key: `dev_output`, `dev_request`, `dev_requests`, `dev_db_schema`, `dev_db_query`, `dev_users`, `dev_user_create`, `dev_session` and `dev_cron`. `dev_session` signs in the bridge's browser and is not listed to the agent. They ask for that proof on an exposed address too.

`gofastr dev mcp` serves `dev_status` and `dev_output` over stdio while the app is down, and adds `dev_restart`, `dev_call` and the `browser_` tools.

An app with its own accounts can offer them to these tools: implement `framework.DevPeople` and pass it to `app.SetDevPeople` before the app starts. `battery/auth` does this for you. Outside `gofastr dev` the call does nothing.

An app adds or replaces dev tools with `app.AddDevTool`: see [Add your own tools](dev-livereload.md#add-your-own-tools). See [Dev loop and agents](dev-livereload.md#dev-loop-and-agents) for the arguments, client setup and opt-out.

## MCP Apps & widget client

`RegisterApp(mcp.AppConfig{...})` registers an interactive HTML `ui://` resource and its launching tool together. Configure iframe CSP allowlists via `mcp.AppCSP` (`ConnectDomains`, `ResourceDomains`, `FrameDomains`, `BaseURIDomains`). Wrapping `AppConfig.Handler` with `mcp.Gated` (or `mcp.Decorate` around it) gates the `ui://` resource (`resources/list`, `resources/read`, and `list_changed` notifications) and hides the app's tool in `tools/list` for refused callers.

Because chat hosts render widgets inside sandboxed iframes on their own origin, inline the widget client script using `mcp.WidgetDocument` (recommended—see [agent-host.md](agent-host.md)) or `mcp.WidgetClientJS()`:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core/mcp"

var widgetHTML string
-->
```go
widgetHTML = "<script>" + string(mcp.WidgetClientJS()) + "</script>"
```

Inside the iframe, `window.__gofastrMcpApp` speaks ext-apps `2026-01-26` JSON-RPC over `postMessage` (`window.parent` only):

- **Handshake & theme:** `connect(appCapabilities, timeoutMs?, appInfo?)` negotiates `ui/initialize`, applies `hostContext.theme` (`data-theme`, `color-scheme`, CSS variables, fonts) automatically, and sends `ui/notifications/initialized`. Read merged context with `hostContext()`.
- **Widget → host:** `callTool`, `readResource`, `openLink`, `requestDisplayMode`, `message`, `updateModelContext`, `request(method, params)`, `sizeChanged`, `notify(method, params)`.
- **Host → widget:** `onToolInput`, `onToolInputPartial`, `onToolResult`, `onToolCancelled`, `onHostContextChanged`, `onMessage`, `on(method, handler)`, and `onResourceTeardown(handler)` (handles `ui/resource-teardown` before teardown).
- **Client rejection codes:** `E_TIMEOUT` (default 30s), `E_SATURATED` (64 in-flight cap), `E_SEND`, `E_TEARDOWN`.

## Common mistakes

- **Checking auth inline inside a raw tool handler instead of `WithToolGate` or `mcp.Gated`.** An inline check runs only after schema validation on `tools/call` and leaves the tool's schema visible in `tools/list` and `list_changed` notifications; use `WithToolGate` (or wrap the handler with `mcp.Gated`) to hide restricted tools from listings and notifications too.
- **Checking auth inside a resource contents func instead of `WithResourceGate`.** Without `WithResourceGate`, the URI/description remain visible in `resources/list` and receive update notifications.
- **Serving `ListTools()` remotely.** It skips all gates—always use `ListToolsFor(ctx)` or the transport handler.
- **Loading the widget client via `<script src>`.** Sandboxed MCP App iframes resolve relative URLs against the chat host, not your server. Always inline `mcp.WidgetClientJS()` or use `mcp.WidgetDocument`.
- **Trusting `RequestMeta` (`openai/subject`) for authorization.** `_meta` is unauthenticated client input; authorize using your auth middleware.
- **Leaving annotation hints `nil` expecting `false`.** Unset hints are omitted from `tools/list`, and MCP clients default a missing `destructiveHint` to `true`. Set hints explicitly with `mcp.Bool`.
- **Running replicas without an app secret.** With `GOFASTR_SECRET` set, every replica signs list cursors with the same key, so page two can reach any replica; without it each replica picks its own key, and with `WithMCP` a declared shape of more than 1 replica logs a warning. SSE notifications stay process-local: use sticky sessions for `/mcp` or tolerate reconnect/re-list.

### Extension capability advertisement

`Server.RegisterExtension(name, capability)` registers public, JSON-object capability metadata before serving. It appears under `capabilities.extensions` in both `initialize` and `server/discover`. The name follows the MCP `_meta` key grammar, `vendor.example/name` (dot-separated prefix labels, a slash, then a name that starts and ends with a letter or digit), and is at most 256 bytes; the capability must marshal to a JSON object of at most 64 KiB. The server copies the JSON value, rejects duplicates and invalid declarations, and omits the field when no extensions are registered. Advertisement does not register methods, authorize calls or assert host support. Do not include credentials or private data in discovery metadata.
