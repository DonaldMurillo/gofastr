# Custom endpoints

CRUD routes cover standard record operations, and plain `app.Router()` handlers cover arbitrary HTTP routes. When you want a custom action that also appears in OpenAPI and optionally publishes an MCP tool, declare an `Endpoint` (either on an entity or in `gofastr.yml`).

## Declaring custom endpoints in Go

Attach `Endpoints` to an entity in `EntityConfig` (or register standalone routes directly on `app`):

```go
app.Entity("reports", framework.EntityConfig{
	Fields: []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
	},
	Endpoints: []entity.Endpoint{
		{
			Name:        "regenerate",
			Method:      "POST",
			Path:        "{id}/regenerate",
			Description: "Rebuild the report snapshot from current data.",
			MCP:         true,
			Handler:     regenerateReportHandler,
			MCPHandler:  regenerateReportMCPHandler,
		},
	},
})
```

Key behaviors:
- **Path mounting:** a relative `Path` (no leading `/`, such as `"{id}/regenerate"`) joins the entity's route prefix (e.g., `/api/reports/{id}/regenerate`). A `Path` starting with `/` mounts at that literal absolute path instead.
- **`MCPHandler` required when `MCP: true`:** enabling `MCP: true` without setting `MCPHandler` fails registration.
- **Independent of `Exposure.CRUD`:** setting `CRUD: false` disables only generated CRUD routes; declared `Endpoints` still mount, and an endpoint with `MCP: true` still registers its MCP tool regardless of `Exposure.MCP`.
- **Reserved EntityUI paths:** if you use `framework/entityui`, custom entity endpoints cannot claim `POST _bulk`, `GET _export.csv`, or `POST _pick` — registration rejects collisions in either order.

## Catch-all routes in OpenAPI

A Go endpoint ending in `{path...}` appears in OpenAPI as `{path}`, with one
required path parameter named `path`. Its description notes that the value may
contain slashes. OpenAPI has no standard way to express a wildcard that spans
multiple segments, so generated clients may not handle slash-containing values
as intended.

OpenAPI does not allow separate path items that differ only in wildcard names,
such as `/files/{file}` and `/files/{path}`. When a catch-all would create
such a path item or would repeat a method on the same path item, it goes under
`x-gofastr-catch-all-operations` instead. The single-segment operation, if
present, keeps its standard method key. A catch-all stays under a standard
method key when its normalized template matches the path item's template and
no single-segment operation of the same method uses that template shape.

The extension uses lowercase method keys (such as `get`). Each entry contains
`path` (the catch-all's OpenAPI template) and `operation` (the complete OpenAPI
operation). GoFastr's API reference page lists these catch-all operations.
Clients that ignore extensions do not see them.

## Auth and `MCPGate`

Both the HTTP route and its MCP tool require a signed-in caller (`framework.MCPRequireUser()`) by default unless `Public: true` is set. The catch is that arbitrary HTTP route middleware (such as custom role or rate-limit wrappers) does **not** run on the MCP path, and setting `Endpoint.MCPGate` **replaces** the default `MCPRequireUser()` check rather than narrowing it—so any custom `MCPGate` must enforce authentication itself (for example by calling `framework.MCPRequireUser()` first inside the gate). Permission checks inside `MCPHandler` or a `Decider` supplement authentication rather than replacing it (a `Decider` can return `access.DecisionAllow` even for an anonymous caller if the gate does not require a signed-in user). In OpenAPI, `Hidden: true` fields in `InputSchema` are omitted from path, query, and body parameters, and `RequestView` omits non-public custom endpoints for anonymous callers and non-GET/HEAD/OPTIONS custom endpoints when a scoped token lacks `<table>:write`.

## MCP tool hints

In Go, set `MCPAnnotations` (`*mcp.Annotations`) on `entity.Endpoint` so agent clients know whether the action is read-only, destructive, idempotent, or open-world. In `gofastr.settings.yml` (or a top-level `endpoints:` section in `gofastr.yml`), configure the same metadata under `hints:` with required `entity`, `handler` (pointing to an owned file under `entities/`, not the generator-owned `entities/<entity>.go`), and relative `path`:

```yaml
endpoints:
  - name: archive_old_reports
    entity: reports
    method: POST
    path: archive-old
    handler: entities/reports_endpoints.go#ArchiveOldReports
    mcp: true
    hints:
      destructive: true
      idempotent: true
```

In `gofastr.yml`, declaring top-level `endpoints:` wires routes into `gofastr.settings.yml` and codegen. See [App specs](app-spec.md#custom-endpoints-endpoints).

## Common mistakes

- **Adding a leading `/` to an entity endpoint `Path`:** `Path: "/{id}/regenerate"` mounts at the root instead of `/api/reports/{id}/regenerate`. Omit the leading slash for entity-relative paths.
- **Setting `MCP: true` without `MCPHandler`:** registration rejects an MCP-enabled endpoint that has no `MCPHandler`.
- **Assuming HTTP route middleware protects the MCP tool (or that `MCPGate` stacks on top of login):** both paths require login unless `Public: true`, but extra route middleware does not run on MCP calls, and a custom `MCPGate` replaces `MCPRequireUser()`—check authentication as well as role/permission inside `MCPGate`.
- **Assuming `CRUD: false` also disables custom `Endpoints`:** `CRUD: false` turns off only generated CRUD routes; remove or gate custom endpoints separately.
- **Colliding with EntityUI reserved paths:** `POST _bulk`, `GET _export.csv`, and `POST _pick` belong to `framework/entityui`.
- **Omitting `MCPAnnotations` / `hints:` on destructive MCP endpoints:** mark mutating or irreversible tools destructive so agent harnesses prompt before calling them.
