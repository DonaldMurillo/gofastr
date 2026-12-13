# A2A: Agent-to-Agent protocol

`framework.WithA2A` mounts an Agent2Agent (A2A) v1.0 JSON-RPC task exchange (default `/a2a`), paired with `uihost.WithAgentCard` (or `uihost.WithAgentReady`) to publish the Agent Card at `/.well-known/agent-card.json`.

## Quickstart

Configure discovery metadata on the UI host (`uihost.WithAgentCard`), and configure the task exchange and skills on `framework.WithA2A`:

```go
host := uihost.New(site,
	uihost.WithAgentCard(uihost.AgentCardConfig{
		Name:        "Support Triage Agent",
		Description: "Classifies and routes customer support tickets.",
		A2AEndpoint: "/a2a",
	}),
)

app := framework.NewUIHostApp(host,
	framework.WithDB(db),
	framework.WithA2A(framework.A2AConfig{
		Path:   "/a2a",
		Skills: []a2a.Skill{triageSkill}, // or enable entity MCP tools for derived entity skills
	}),
)
```

`App.Start` fails if neither hand-written `Skills` nor entity-derived skills are present. In a role-split deployment (`GOFASTR_ROLE=agent`), GoFastr serves `/a2a` alongside `/mcp`, `/healthz`, and `/readyz` without exposing browser pages or entity CRUD routes (see [Agent host](agent-host.md) and [Horizontal scaling](scaling.md)).

## Tasks and lifecycle

A2A v1.0 organizes asynchronous agent work around JSON-RPC methods `SendMessage`, `SendStreamingMessage`, `GetTask`, and `CancelTask` (plus `GetExtendedAgentCard` when `ExtendedCard` is configured):
- **States:** `submitted` → `working` → `input-required` / `completed` / `failed` / `canceled`.
- **Streaming:** `SendStreamingMessage` streams status updates and partial artifacts over SSE.
- **Persistence:** `A2AConfig.Store` defaults to an SQL store on `App.DB` (or an in-memory store when no DB is configured).
- **Graceful shutdown:** `App.Shutdown` cancels in-flight A2A task contexts and waits for them to drain before closing batteries and the database.

## Auth and owner scoping

`/a2a` sits on your app's router middleware chain (`Cookie`, `Authorization`, `X-API-Key`) with automatic owner, tenant, and token-scope isolation, and **rejects anonymous callers before dispatch** — even for skills backed by public entities:
- **Fail-closed task isolation:** every A2A task is bound to the caller's owner ID, tenant ID (when multi-tenant), and token scopes. One caller cannot read (`GetTask`), subscribe to, or cancel (`CancelTask`) another caller's task ID — foreign task IDs return not-found (`-32001`). Active SSE streams (`SendStreamingMessage`, `SubscribeToTask`) close on re-check if the owner is revoked, the tenant switches, or the caller's scopes change.
- **Embed grants refused:** requests authenticated by a `framework/embed` grant (`X-Gofastr-Embed`) answer `403` with `Cache-Control: no-store` and JSON-RPC `-31403` before dispatch, matching `/mcp` and `/.debug/*`.
- **Cross-site request checks:** `POST /a2a` refuses cross-origin `Origin` headers with `403`, and refuses any request carrying `Sec-Fetch-Site: cross-site` or `same-site` (on any header line, case-insensitively) with `403` before `Config.Owner` runs unless its single `Origin` value is itself listed in `AllowedOrigins`.
- **Gated entity skills:** derived `entity.*` skills check `MCP.ListToolsFor` before validating the message, so callers refused by `WithMCPGate` get the gate's refusal without seeing the entity's operation list, and operations hidden by `SetCallGate` or a per-tool gate are omitted from error messages.
- **Push-notification safety:** internal/private webhook URLs are refused with a fixed message that never names resolved IP addresses or internal hostnames (unless `AllowPrivatePush` is set), and a supplied `PushOptions.Client` is cloned with redirects disabled and its `CookieJar` cleared so cookies never carry across deliveries.
- **Scoped tokens:** restrict service-to-service agent callers with scoped API tokens rather than admin credentials.

With no `WithDB` and no `A2AConfig.Store`, tasks live in an in-memory store. A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) of more than 1 replica refuses it, and one that scales to zero warns.

## Common mistakes

- **Configuring `Name`/`Description`/`URL` on `framework.A2AConfig`:** Agent Card metadata belongs on `uihost.WithAgentCard` (or `uihost.WithAgentReady`), not `A2AConfig`.
- **Starting `WithA2A` with zero skills:** supply at least one `a2a.Skill` in `A2AConfig.Skills` or register an entity with `Exposure.MCP: true` (unless `DisableEntitySkills: true`).
- **Ignoring `ctx.Done()` inside custom A2A skill handlers:** prevents `CancelTask` and `App.Shutdown` from stopping runaway work cleanly.
- **Treating task IDs as capability secrets without owner scoping:** rely on GoFastr's owner scoping and authentication so callers can only access their own tasks (anonymous requests are rejected before skill dispatch).
- **Forgetting to set `BaseURL` on `uihost.WithAgentReady` / `WithSitemap`:** the Agent Card advertises your canonical origin to discovering agents; a localhost origin breaks remote clients.
