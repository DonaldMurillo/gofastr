# Query DSL

Every CRUD list route (`GET /<table>` and `GET /<table>?stream=true`) supports filtering, full-text search, sorting, field selection, and pagination through URL query parameters — all evaluated server-side in SQL. The generated `<table>_list` MCP tool takes the same filters, search, sorting and offset pagination as typed arguments, but not field selection (`fields`) or a `cursor` ([MCP tool arguments](#mcp-tool-arguments)).

## Filter operators

Pass column names directly for equality, or append an operator suffix (`<field>_<op>=<value>`):

| Suffix | Meaning | Example |
| --- | --- | --- |
| *(none)* | Equals | `?status=open` |
| `_ne` | Not equal | `?status_ne=archived` |
| `_gt`, `_gte` | Greater than / or equal | `?amount_gte=100` |
| `_lt`, `_lte` | Less than / or equal | `?created_at_lt=2026-01-01T00:00:00Z` |
| `_like` | Contains the text, ignoring case (`%` and `_` match themselves) | `?title_like=invoice` |
| `_in` | Comma-separated set | `?status_in=draft,sent` |

Multiple query parameters combine with `AND`. Use `_in` to match any listed value; repeating a non-`_in` parameter returns `400`. Unknown fields, `Hidden` fields, and `NoQuery` fields are rejected with `400`.

### Columns named like a list control

The bare keys `page`, `limit`, `per_page`, `offset`, `sort`, `cursor`, `direction`, `where`, `fields`, `include`, `trashed` and `stream` always mean the list control, even when the entity has a column of the same name. `?direction=forward` or `?direction=backward` sets the cursor direction when `cursor` is present (`?direction=desc` returns `400` with `cursor`; without `cursor`, offset pagination ignores `direction`); it does not filter a `direction` column. Filter that column with the bracket key: `?direction[eq]=in`. The other operators keep their suffix keys (`?direction_ne=out`). `q` follows the same rule only when the entity has `SearchFields` (see below); without them, `?q=` filters a column named `q`.

Every surface that names filter keys spells such a column's equality filter in bracket form, so you can see why a bare key did not filter:

- the entity's `llm.md` marks the field "filter with `direction[eq]=`: a bare `direction=` is the list control";
- the OpenAPI document lists the `direction[eq]` parameter, described as the bracket form;
- the `<table>_list` MCP tool takes `direction[eq]`, with the same description;
- the generated SDK readmes list each such field, and the generated CLI sends the bracket key;
- a process module's `host.entity.query` filter may name the column bare: the broker sends its bracket key;
- mounting the entity's CRUD routes logs one line per such field, naming the bracket key.

### Relation filters

Filter across a declared `belongs_to` relation with `<relation>.<field>` (and any operator suffix):

```
GET /api/posts?author.role=editor&author.active=true
```

Relation filters enforce the target entity's read access, `OwnerField`, `MultiTenant`, `SoftDelete`, and `CRUD` visibility. Filtering across an entity the caller cannot read (or a `CRUD: false` entity) returns `403`.

## Search (`?q=`)

`?q=term` searches every column listed in `EntityConfig.SearchFields` (case-insensitive substring match, combined with `OR` across search columns and `AND` with other filters). Sending a non-blank `?q=` on an entity without `SearchFields` returns `400 search_not_configured`.

With `SearchFields` configured, use `q[eq]=value` or the column's distinct wire name to filter a column named `q` alongside the search.

## Sorting (`?sort=`)

Pass a comma-separated list of columns; prefix with `-` for descending:

```
GET /api/tickets?sort=-priority,created_at
```

When `?sort=` is omitted, the handler falls back to primary key order. Sorting on `Hidden`, `NoQuery`, or `JSON` fields is rejected with `400`. The filter text's `dsl.ParseSort` applies the same rule: both check a name through `filter.NewSortIndex(fields).Column`, which resolves a wire name to its column and refuses a `Hidden`, unknown, `NoQuery`, or `JSON` name.

When cursor pagination is active, `?sort=` is validated and then ignored—cursor walks always order by `EntityConfig.Pagination.CursorFields` (see [Cursor pagination](cursor-pagination.md)).

## Pagination and streaming

- **Offset mode:** `?page=2&limit=20` or `?offset=40&limit=20`. `limit` defaults to `20` and clamps to `Pagination.MaxListLimit` (`100` when unset, max `1000`). Deep skips past `MaxOffset` return `400 offset_too_large`.
- **Cursor mode:** `?cursor=<token>&limit=20` when `EntityConfig.Pagination.CursorFields` is configured.
- **Streaming:** `?stream=true` writes the usual JSON answer row by row instead of building the full page in memory, with the same filters, scopes, and offset ceiling.

## Sparse fieldsets (`?fields=`)

Request a subset of columns with `?fields=id,title,status` (primary key fields and `Required` non-`Hidden` fields are always included; requesting a `Hidden` or unknown field returns `400`).

## Programmatic DSL (`framework/dsl`)

For saved views or server-side query strings (such as `DisplayConfig.Views`), `framework/dsl` parses and compiles chained DSL expressions against your entity registry:

```go
parsed, err := dsl.ParseDSL(`tickets.where(status="open").order(-created_at).limit(20)`)
qb, err := dsl.BuildDSLQuery(app.Registry, `tickets.where(status="open").order(-created_at).limit(20)`)
```

Separate each call from the preceding entity or call with a dot. End the
expression with the entity name or the closing parenthesis of the last call.
Use `.order(created_at)` for ascending order. Both `.order(-created_at)`
and `.order(created_at desc)` sort newest first. A descending sort cannot
be combined with `.after(...)`.

> **Security warning:** `dsl.BuildDSLQuery` checks field names, `Hidden`, and `NoQuery`, but it applies **no** `OwnerField`, `MultiTenant`, `ReadScope`, or `SoftDelete` scoping. Always append your caller/tenant/soft-delete predicates to `qb` before executing it on behalf of a user, or use `crud.TypedQuery`, which enforces `OwnerField`, `MultiTenant`, and `SoftDelete` automatically (failing closed when `ctx` carries no owner on an `OwnerField` entity unless opted in with `owner.AllowCrossOwner(ctx)`).

## SQL builders (`core/query`)

### Programmatic inserts

When using `core/query`, pass one value per column to `Columns` and `Values`, in
the same order. `InsertBuilder.Build` panics if the counts differ. If both lists
are empty, the builder emits `INSERT INTO … DEFAULT VALUES`.

### Programmatic updates

When building an update with `query.Update`, call `Set` for each assignment.
With no assignments, `UpdateBuilder.Build` panics with
`query: UPDATE <table> has no Set assignments` instead of producing invalid
SQL. When building updates from optional fields, handle the no-fields case
before calling `Build`.

### Table, column, sort and cursor names

`Order`, `OrderPinNulls`, `OrderTerm`, and `Cursor` accept plain, dotted, or double-quoted SQL identifiers (such as `"first name"`, `"a.b"`, `"weird""name"`, or `"posts".order`). Every unquoted keyword part is quoted for you.

Table names take the same forms, and `From` and `Join` also take an alias (`posts AS p`). `Select`, `Matching` and `Returning` also take `*`, `posts.*`, an integer literal, and a name followed by `||''`, such as `created_at||''`. `Columns` and `Set` take one name with no dot.

The builders refuse any other name, including one with a stray space: it is written as `!`, and the database reports a syntax error when the statement runs. Earlier releases removed the bad characters and used what was left, which could be another table or column. Write an expression such as `lower(name)` in SQL yourself instead of passing it as a name.

## MCP tool arguments

The generated `<table>_list` MCP tool accepts the same filter keys as typed JSON arguments (`status`, `amount_gte`, `status_in: ["draft", "sent"]`). For `_in`, pass a non-empty JSON array whose elements contain no commas. The equality filter on a column named like a list control takes the bracket key, such as `page[eq]` ([Columns named like a list control](#columns-named-like-a-list-control)), so the tool's own `page`, `sort` and other arguments keep their meaning and type.

The tool's input schema sets `additionalProperties: false` and lists only `page`, `limit`, `per_page`, `offset`, `sort`, `q` (when the entity has `SearchFields`) and the filters it advertises. Any other argument, a `Hidden` or `NoQuery` field's filter, an operator the field's type refuses, `fields` or `cursor` included, is refused instead of being dropped, so a call never returns a wider page than it asked for.

## Common mistakes

- **Putting `CursorFields` at the top level of `EntityConfig`:** cursor fields live under `EntityConfig.Pagination.CursorFields`.
- **Filtering or sorting on `Hidden`, `NoQuery`, or `JSON` columns:** rejected with `400`. `Hidden` and `NoQuery` block side-channel value leaks; `JSON` columns do not support filter operators or SQL ordering.
- **Passing commas inside an `_in` value:** `_in` splits on commas; values containing commas cannot be matched via `_in`.
- **Filtering across a `CRUD: false` relation over HTTP:** cross-entity filters respect target exposure and return `403`.
- **Deep offset pagination (`?page=50000`):** rejected with `400 offset_too_large`. Configure `EntityConfig.Pagination.CursorFields` for large datasets.
