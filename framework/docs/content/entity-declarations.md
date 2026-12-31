# Entity declarations

Entities are optional in GoFastr. When you want a database table with migrations, typed Go queries, a REST API, OpenAPI, and optional MCP tools from one declaration, register it with `app.Entity(name, framework.EntityConfig{...})`.

> **Security default:** An entity registered without `Scope.OwnerField`, `Exposure.Access`, or `Exposure.Public` requires an authenticated session for every CRUD operation (anonymous callers get `401`). That blocks anonymous access, but it does **not** isolate rows by user — without `Scope.OwnerField`, any signed-in user can read or modify any other user's rows.

```go
crudEnabled := true
app.Entity("tickets", framework.EntityConfig{
	Fields: []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "status", Type: schema.Enum, Values: []string{"open", "closed"}, Default: "open"},
		{Name: "body", Type: schema.Text},
	},
	Scope: &framework.ScopeConfig{
		OwnerField: "user_id",
		SoftDelete: true,
	},
	Pagination: &framework.PaginationConfig{
		CursorFields: []string{"created_at", "id"},
		MaxListLimit: 100,
	},
	Exposure: &framework.ExposureConfig{
		CRUD: &crudEnabled,
		MCP:  true,
		Access: framework.AccessControl{
			Read:   "tickets:read",
			Create: "tickets:write",
			Update: "tickets:write",
			Delete: "tickets:write",
		},
	},
})
```

In Go, `EntityConfig` always uses the grouped sub-configs: `Scope` (`*framework.ScopeConfig`), `Pagination` (`*framework.PaginationConfig`), and `Exposure` (`*framework.ExposureConfig`). In `gofastr.yml`, flat shorthand keys are accepted alongside the grouped maps, but setting both with conflicting values is a decode error.

## What registering an entity publishes

Omitting `Exposure` does **not** hide the entity — `Exposure.CRUD` is a `*bool` where `nil` means **on**. Registering `"posts"` mounts:

- `GET /posts`, `GET /posts/{id}`, `POST /posts`, `PUT /posts/{id}`, `PATCH /posts/{id}`, `DELETE /posts/{id}`
- `POST /posts/_batch`, `PATCH /posts/_batch`, `DELETE /posts/_batch` (see [Batch endpoints](batch-endpoints.md))
- `POST /posts/{id}/transitions/{key}` when `States` declares a non-system transition (see [States](states.md))
- `GET /posts/_events` (SSE stream; see [Entity events](events.md))
- `GET /posts/llm.md` (machine-readable route guide matching the mounted surface, wire casing, and limits)

A JSON write body (`POST`, `PUT`, `PATCH`) must be an object: JSON `null` returns `400` and runs no hook. Send `{}` to create a record from its defaults. The generated MCP create tool sends `{}` when called without arguments.

`GET /openapi.json` stays authenticated unless explicitly exposed, and documents the same pagination limits (`crud.ListLimits`), the `?where=` and `?trashed=` read parameters, the query keys you allow with `AllowedFilterParams`, the relations a list can filter through (named in the operation's description, not as one parameter per field), the `multipart/form-data` body of an entity with `File` or `Image` fields, and the refusals each route answers: `400`, `401`, `403`, `404`, `409`, `413`, `415`, `422`, and `429` from `_events` when a caller holds too many streams.

**MCP tools are off by default** in production (`Exposure.MCP: true` opts in). Under `gofastr dev`, every CRUD-enabled entity exposes its data tools automatically so local agents can inspect and mutate data without extra flags.

To keep an entity internal (migrated and usable from Go via `app.CrudHandler("posts")` and typed queries, with zero generated HTTP routes or MCP tools):

```go
noCRUD := false
app.Entity("posts", framework.EntityConfig{
	Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
	Exposure: &framework.ExposureConfig{CRUD: &noCRUD},
})
```

Rules for `CRUD: false`:
- Combining `CRUD: false` with `MCP: true` fails registration (`framework.ValidateExposure` checks the same rule) because generated MCP CRUD tools dispatch through the HTTP handlers.
- Other entities cannot reach a `CRUD: false` entity over HTTP via `?include=`, `?rel.field=` filters, or cascade writes (those return `403`). A `belongs_to` foreign-key write still validates the referenced row against the target's scopes and hooks without leaking target fields.
- A `crud.Reader` refuses to read a `CRUD: false` entity, directly or through a relation, unless it sets `Reader: true`. Such an entity often has no `Access.Read` rule, owner or tenant scope, so without the flag a Reader would hand its rows to any signed-in caller. With the flag, its own gates and scopes still run, and HTTP keeps refusing it. Registration rejects `Reader` with CRUD on. In `gofastr.yml` or a JSON declaration, set it under `exposure`, as `crud: false` and `reader: true`.
- Custom `Endpoints` declared on the entity still mount even when `CRUD: false`; give them explicit middleware and `MCPGate` rules (see [Custom endpoints](endpoints.md)).
- When building a handler manually, always use `crud.NewCrudHandler(ent, db)` so the SQL dialect is cached once at construction.

## Fields and wire names

Declare columns with `[]schema.Field`. Core field types (`schema.FieldTypeLabel` maps them for docs and SDKs):

| Type | Go constant | Notes |
| --- | --- | --- |
| String / Text | `schema.String`, `schema.Text` | Short strings (`VARCHAR`) and long bodies (`TEXT`) |
| Numbers | `schema.Int`, `schema.Float`, `schema.Decimal` | Decimals travel on the wire as strings to avoid float drift |
| Boolean | `schema.Bool` | `true`/`false` |
| Time / Date | `schema.Timestamp`, `schema.Date` | RFC 3339 timestamps and calendar dates (`2006-01-02`). An in-process write (`CreateOne`, a hook's body) may also set a Timestamp to a `time.Time` or `*time.Time`; a zero `time.Time` is stored as year 1, so leave the key out for no value |
| Enum | `schema.Enum` | Requires `Values: []string{...}` |
| JSON | `schema.JSON` | JSON values Postgres `jsonb` stores, on every database; refused by filters and sorts |
| Media | `schema.File`, `schema.Image` | Stored keys / URLs (see [Uploads](uploads.md) and [Image processing](image.md)) |
| Relation | `schema.Relation` | Foreign key pointing to `To: "other_entity"` |
| UUID | `schema.UUID` | Auto-generated or caller-supplied UUIDs |

`entity.FieldTypeNames()` returns the names a JSON declaration's `type`
(`entity.FieldDeclaration`) takes.

On SQLite, send large integral decimals as plain integer strings. For
example, a `DECIMAL(19,0)` column stores `"999999999999999000"` exactly.
The equivalent `"999999999999999e3"` would round during SQLite's integer
conversion, so validation returns `decimal_rounding`
(`schema.ReasonDecimalRounding`).

A JSON field refuses on every database what Postgres `jsonb` cannot store. A
number with more than 131072 digits before the decimal point or 16383 after
it (`1e200000`) returns `json_number_range` (`schema.ReasonJSONNumberRange`).
A NUL, or half of a surrogate pair written as an escape (`\ud800`) in a value
sent as JSON text, returns `invalid_text` (`schema.ReasonInvalidText`).

Useful `schema.Field` options: `Required`, `Unique`, `Default`, `Min`, `Max` (numeric bounds or string min/max length), `Pattern` (an RE2 expression the text must match), `WireName` (override JSON key; defaults to camelCase), `Hidden` (omitted from HTTP responses and queries), `NoQuery` (refused by filters, sorts, stats, charts, and activity diffs), `ReadOnly` (server-owned), and `AutoGenerate` (`schema.AutoUUID`, `schema.AutoTimestamp`, `schema.AutoIncrement`).

A form posts an untouched field as `""`. For an optional text field whose `Min` or `Pattern` refuses `""`, GoFastr reads that as no value: a create stores the `Default`, or `NULL` without one, and an update stores `NULL`. An optional text field that allows `""` stores it.

## Record ids

By default, every entity gets a generated UUID `id` primary key (`schema.UUID` + `schema.AutoUUID`). Override it with `PrimaryKey`:

- **Single caller-assigned or custom key:** declare the column in `Fields` (e.g., `code` with `Required: true`, or `id` with `Type: schema.Int`, `AutoGenerate: schema.AutoIncrement`) and set `PrimaryKey: []string{"code"}`.
- **Composite primary key:** pass multiple column names (`PrimaryKey: []string{"student_id", "course_id"}`; in YAML, [`primary_key:`](app-spec.md#composite-keys-primary_key)). Routes match one path segment per key column and join them with `entity.JoinKey` in Go.
- **No synthetic `id`:** when `PrimaryKey` is set, GoFastr does not add an extra `id` column.

## Relations and composite keys

Declare relationships in `Relations: []entity.Relation{...}` alongside foreign-key fields, setting `Type`, `Name`, `Entity` (the target entity/table name), and `ForeignKey []string`:

- `entity.RelManyToOne` (`belongs_to` in YAML — `ForeignKey` lives on this entity pointing at `Entity`)
- `entity.RelHasMany` / `entity.RelHasOne` (`has_many` / `has_one` — `ForeignKey` lives on `Entity`)
- `entity.RelManyToMany` (`many_to_many` — uses a `Through` pivot table)

`(*Entity).ForeignKeyTo("customers")` returns the entity's own columns that point at `customers`: the key of its first `belongs_to` to it, or nil when it has none. Asked about the entity itself, it returns the key of its first relation to itself, whatever the type. A key that holds a `Hidden` or `NoQuery` column comes last, whatever its place in the list.

For composite keys, `Relation.ForeignKey` and the target's `PrimaryKey` pair column-for-column in declaration order. Foreign keys are validated on write against the target entity's active scopes (owner, tenant, soft delete, `ReadScope`, and `Before` hooks); an inaccessible target returns `404` rather than revealing existence.

Use `?include=` to eager-load relations on HTTP reads — see [Includes](includes.md).

## Per-user owner scoping (`OwnerField`)

Set `Scope.OwnerField` on any entity that holds per-user rows to enable automatic owner scoping:

```go
app.Entity("notes", framework.EntityConfig{
	Fields: []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "user_id", Type: schema.String},
	},
	Scope: &framework.ScopeConfig{OwnerField: "user_id"},
})
```

What `OwnerField` enforces automatically:
- **Create:** stamps the column from the authenticated caller's ID, overwriting any client-supplied value.
- **List / Count / Stream / Events:** appends `WHERE <owner_field> = <caller_id>`.
- **Get / Update / Delete / Transitions:** scopes the lookup to the caller's ID so another user's row returns `404`.
- **Fail-closed:** if `OwnerField` is set, every request fails with **401 until an owner extractor is registered** and auth middleware (such as `auth.SessionMiddleware`) attaches the signed-in user to the request context. Importing `battery/auth` registers the extractor automatically; for existing authentication, [set the owner extractor per app or per context](auth.md#use-an-existing-login-for-row-ownership).

### Default CRUD authentication

| Declaration | Anonymous caller | Signed-in user |
| --- | --- | --- |
| Default (no `OwnerField`, `Access`, `Public`) | `401` | Full CRUD on all rows |
| `Scope.OwnerField` set | `401` (and **401 until an owner extractor is registered**) | Full CRUD on own rows only |
| `Exposure.Access` set (at least one verb non-empty; an empty `AccessControl{}` has `Declared() == false` and leaves the default session gate active) | Disables the `401` session gate: gated verbs return `403` (unless a `Decider` allows), blank `Read` is open (`200`), and blank write verbs return `403` to everyone | Checked per verb (`Read`, `Create`, `Update`, `Delete`); blank `Read` is allowed, blank write verbs return `403` |
| `Exposure.Public: true` | Allowed on every CRUD verb | Allowed on every CRUD verb |

Combine `Scope.OwnerField` with `Exposure.Access` when you need both per-user isolation and role/permission gates, or set `Scope.CrossOwnerRead` (`cross_owner_read:` in YAML) to let staff/admin roles read across owners while keeping writes owner-scoped:

```yaml
# gofastr.yml
entities:
  - name: tickets
    owner_field: user_id
    cross_owner_read: tickets:read:all
    fields:
      - name: subject
        type: string
```

`Exposure.ReadScope` keeps rows out of reads by fixed column values. Here visitors read only published posts, and only roles with a permission write:

```go
Exposure: &framework.ExposureConfig{
	Access: framework.AccessControl{Create: "posts:write", Update: "posts:write", Delete: "posts:write"},
	ReadScope: &framework.ReadScopeConfig{
		Filter:       []framework.RowPredicate{{Field: "status", Value: "published"}},
		Unrestricted: "posts:review",
	},
},
```

```yaml
exposure:
  access:
    create: posts:write
    update: posts:write
    delete: posts:write
  read_scope:
    unrestricted: posts:review
    filter:
      - field: status
        value: published
```

- `Filter`: a row must match every entry. `Op` is `eq` (the default) or `neq` with one `Value`, or `in` or `not_in` with a `Values` list. `Field` is a column of this entity.
- `Unrestricted`: the permission that lifts the filter. Left blank, every signed-in caller reads all rows and only anonymous callers are filtered.
- It filters reads only: with `Public: true` and no `Access`, a visitor can still change a row they cannot read. Limit writes with `Exposure.Access`, `Scope.OwnerField` or a `Before` hook.
- The values are the same for every caller. For a rule that depends on who asks, such as "technicians see the jobs assigned to them", add a condition in the [`BeforeList` and `BeforeGet` hooks](hooks-and-transactions.md).

See [Access control](access-control.md) for `RolePolicy` grants and per-row `Decider` hooks, and [Multi-tenancy](multi-tenant.md) for `Scope.MultiTenant`.

Set `Scope.SoftDelete: true` to mark deletions with `deleted_at` instead of removing rows, hiding deleted rows from normal queries. Auto-CRUD mounts no restore route: the admin battery has one, and `entityui`'s `RestoreHandler(entity)` serves one you mount yourself.

## Pagination and offset ceilings

Configure list behavior via `Pagination: &framework.PaginationConfig{...}`:
- `MaxListLimit`: caps `?limit=` (default `100`, hard ceiling `1000`). Default page size is `20` (or `MaxListLimit` if smaller).
- `CursorFields`: allowlist of columns valid for cursor pagination (see [Cursor pagination](cursor-pagination.md)).

Offset pagination is bounded to prevent deep-scan DoS: requests whose `?offset=` or `(page - 1) * limit` exceeds `CrudHandler.MaxOffset` (default `MaxListLimit * 1000`, i.e., `100,000`; configurable via `WithMaxOffset`) fail with `400 offset_too_large`, including integer-overflow page values. An explicit `?offset=` overrides `?page=`, and the response `page` reflects `offset/limit + 1`.

Direct calls to `ServeStreamingList` use its `page` and `limit` arguments for this check. A valid request `?offset=` takes precedence.

## Strict input mode (`StrictInput`)

By default, CRUD routes ignore unknown keys in write bodies and fall back to default pagination values when `?page=`, `?limit=`, `?per_page=`, or `?offset=` are malformed. Opt in to strict input validation with `framework.WithStrictInput()` (`AppConfig.StrictInput`) for every entity on the app, `EntityConfig.StrictInput: true` (`strict_input: true` in JSON/YAML declarations) for one entity, or `(*crud.CrudHandler).WithStrictInput()` on a standalone handler. Strict input applies to HTTP and MCP routes; in-process Go methods (`CreateOne`, `UpdateOne`, `UpsertOne`, `BatchCreateMany`, `BatchUpdateMany`) stay lenient.

- **Write bodies (`POST`, `PUT`, `PATCH`, `_batch`, multipart, and cascade children):** any top-level key that is not a declared visible field (exact wire name, or column name when `WireName` is unset), a visible `CascadeWrite` relation, or the top-level `_csrf` form token is rejected with `400`. Single writes and multipart forms answer `reason: "unknown_field"`; `_batch` answers `reason: "batch_item"` naming the offending item; nested cascade children answer `reason: "validation_failed"` with `field_reasons.<relation>: ["unknown_field"]`. `Hidden` columns and hidden `CascadeWrite` relations are refused identically to unknown fields so callers cannot probe for them. When enabled on an entity without visible `CascadeWrite` relations, MCP create/update schemas also set `additionalProperties: false`, so the tools take only the names their schema lists (the column name, or `WireName` when set), not the camelCase form HTTP accepts too.
- **Pagination parameters (`GET` list and `ServeStreamingList`):** malformed or non-positive `?page=`, `?limit=`, or `?per_page=` returns `400 invalid_pagination`, and a malformed or negative `?offset=` returns `400 invalid_offset`. Very large positive integers that reach the offset ceiling still return `400 offset_too_large`; overflowing `?page=` alongside `?offset=` or `?cursor=` returns `400 invalid_pagination`.
- **Filter parameters:** unknown filter keys are already refused by default unless `EntityConfig.LenientFilters` is set.

## Screen hints (`display`)

`Display` (`*framework.DisplayConfig`) tells `framework/entityui`, `battery/admin`, and generated screens how to render an entity without coupling schema to HTML:

- `TitleFields`: ordered column names joined with ` · ` to label a record
- `Card` (`*entity.CardFields`): mobile card layout (`Subtitle`, `Badge`, etc.)
- `Columns`: ordered list of table columns
- `Facets`: enum, bool, or relation columns rendered as one-click filter chips above the list
- `Form`: field grouping, sections, help text, and conditional visibility
- `Views`: named filter/sort presets rendered as tabs above the list
- `PageSizes`, `NoDuplicate`, `NoBulk`: page-size choices and row/bulk action toggles

(`SearchFields` sits directly on `EntityConfig`, not on `Display`:)

```yaml
# gofastr.yml
entities:
  - name: articles
    search_fields: [title, body]
    fields:
      - name: title
        type: string
      - name: body
        type: text
```

See [Entity screens (entityui)](entityui.md) for how `Display` renders into list, create, and record pages, [Generated screen files](app-spec.md#generated-screen-files) for how `gofastr generate app` lays out screens, [Additive generation](app-spec.md#additive-generation---add) for adding new entities later, and [Quick scaffolds](app-spec.md#quick-scaffolds-generate-entityscreen) for single-entity scaffolding.

## The typed repository

Code generation (`gofastr generate`) emits a typed Go repository for each entity so application code never deals in `map[string]any`:

- `<Entity>` struct with typed fields and JSON tags matching the wire contract
- `<Entity>Patch` struct with pointer fields for partial updates (omitting state-managed fields when `States` owns them — see [States](states.md))
- Typed `Create`, `Get`, `List`, `Update`, `Delete`, and relation helpers that run through the same hooks and scopes
- One typed column per filterable field for `Query().Where(...)`, such as `InvoicesDueOn.Lt(time.Now())`. Both a `date` and a `timestamp` field get a `framework.TimestampColumn`. One made with `framework.NewDateColumn` compares by day, so a `time.Time` stands for the day its own clock shows. One made with `framework.NewTimestampColumn` compares to the microsecond in UTC

See [Codegen](codegen.md) and [App specs](app-spec.md) for generating typed packages and hooks.

## Custom endpoints and MCP hints

Entities can declare custom HTTP + MCP actions in `Endpoints: []entity.Endpoint{...}` alongside generated CRUD routes. Each endpoint can carry MCP tool annotations (`MCPAnnotations` in Go, or `hints:` in `gofastr.settings.yml`) and an independent `MCPGate`; see [Custom endpoints](endpoints.md#mcp-tool-hints).

## Seeding (`Seed` and `SeedFS`)

Attach an idempotent per-entity seed hook directly on `EntityConfig` instead of hand-rolling startup `db.Exec` helpers:

- `Seed`: `func(ctx context.Context, db *sql.DB) error` — runs once per entity after auto-migrate (tracked in `_gofastr_seeded`, under a Postgres advisory lock unless `MaxOpenConns(1)`, or a SQLite lease row; a failed seed is not rolled back and retries on the next boot).
- `SeedFS` + `SeedPath`: an optional `fs.FS` (for example an `embed.FS`) and file path within it; setting `SeedFS` requires a non-empty `SeedPath`. Inside `Seed`, call `entity.SeedDataFromContext(ctx)` to read the file's bytes.
- For cross-entity or bootstrap seeds (such as an initial admin user), register `app.WithSeed(fn)` on the `framework.App`.

## Common mistakes

- **Omitting `Scope.OwnerField` on user-owned data:** default auth blocks anonymous requests, but every authenticated user can still read and overwrite everyone else's rows until `OwnerField` is set.
- **Expecting `Exposure: nil` to disable routes:** `CRUD` defaults to `true`. Pass `CRUD: &noCRUD` (`false`) to keep an entity Go-only.
- **Setting `MCP: true` with `CRUD: false`:** registration rejects this because MCP CRUD tools route through the HTTP handlers.
- **Constructing `&crud.CrudHandler{...}` directly with a wrapped DB or transaction:** always call `crud.NewCrudHandler(ent, db)` so the SQL dialect is resolved and cached.
- **Putting flat and grouped keys with different values in `gofastr.yml`:** the parser treats conflicting flat/grouped values as an error instead of picking one silently.
- **Forgetting to register an owner extractor when not using `battery/auth`:** `OwnerField` fails closed with `401` until you provide an extractor, for example with `framework.WithOwnerExtractor`.
