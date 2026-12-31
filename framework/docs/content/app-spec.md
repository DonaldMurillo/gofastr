# App specs

A `gofastr.yml` app spec is an optional, one-shot scaffolder. Declare your app settings, entities, screens, navigation, seed data, and endpoint stubs in YAML (or JSON), run `gofastr generate app`, and get plain Go files you own and edit from that point on.

```bash
gofastr validate gofastr.yml
gofastr generate app gofastr.yml
gofastr generate app specs/ --dry-run --json
```

**The generated Go is the source of truth, not `gofastr.yml`.** There is no runtime YAML loader — at runtime your app calls `entities.RegisterAll(app)` and mounts its screen functions. Once generated, edit the Go directly; you can keep `gofastr.yml` as documentation or delete it.

`gofastr generate app` refuses to overwrite an existing project unless you pass `--force`. If you do pass `--force`, GoFastr checks file provenance markers (see [Codegen](codegen.md#provenance-markers)) and warns loudly about every file you modified since generation before overwriting. Plain `gofastr generate` (which `gofastr build` calls) only runs derived generators listed in [`gofastr.settings.yml`](settings.md) and never regenerates your app scaffold.

Passing a directory (`specs/`) loads every `.yml`/`.yaml`/`.json` file in alphabetical order, concatenates list sections, and merges `app:` key by key (duplicate keys across two files are a hard error).

In a `.json` spec, a key that takes a single value (an access permission, a role, `app.db.driver`, `read_scope.unrestricted`) refuses `{}`; leave the key out for blank.

## What the app generator writes vs. what you hand-write

| Area | Generated from `gofastr.yml` | Hand-written Go |
| --- | --- | --- |
| **Marketing & content pages** | `hero`, `page_header`, `card`, `pricing`, `stat_row`, `callout`, `markdown`, `link_button` blocks from `framework/ui` | Bespoke layouts outside the block catalog |
| **Auth** | Register/login/logout/me routes, session middleware, `login_form`/`signup_form` screens, bootstrap admin | Custom SSO, MFA flows, verification UX |
| **Dashboard charts & stats** | `stat_card`, `bar_chart`, `pie_chart`, `line_chart` bound to `{entity, group_by}` | Multi-entity joins, computed series |
| **Entity lists & records** | `entity_list`, `entity_detail`, and `create:` screens rendered via `framework/entityui` | Multi-step wizards, custom widgets, cross-field validation UX |
| **Client islands** | — | Hand-written (see [Interactive patterns](interactive-patterns.md)) |
| **Admin back-office** | Full CRUD admin (`app.admin`), role-gated | Custom admin workflows |
| **Seed data** | Explicit `rows:` and generated demo rows (`count:`, `weights:`) | Complex relational fixtures |
| **Theme & self-hosted fonts** | Color + font tokens, `app.theme.dark`, header toggle, local `.woff2` files | Per-component CSS token overrides |

## YAML subset

GoFastr parses app specs with its built-in `core/yaml` parser (no third-party YAML dependency).

Supported:
- Indentation-based maps and lists (spaces only; tabs are rejected)
- Quoted and unquoted strings (YAML 1.2 escapes in double quotes; unknown escapes like octal `\101` are errors)
- Inline scalar lists (`[draft, published]`; trailing commas allowed, empty items like `[a,,b]` and text after the closing bracket, as in `[a] [b]`, rejected; quote a pattern such as `"[A-Z][0-9]"`)
- Booleans (`true`/`True`/`TRUE`, `false`/`False`/`FALSE`), nulls (`null`/`Null`/`NULL`/`~`), `int64` integers (including `0o` octal and `0x` hex), and 64-bit floats
- Comments starting with `#` outside quotes

Rejected with line/column errors:
- **Inline/flow maps** (`{type: relation, to: users}` is invalid — always use indented `key: value` lines)
- Anchors, aliases, block scalars (`key: |`, `key: >-`; write the text on one line, in double quotes with `\n` for a line break), YAML tags (`!env`, `!!str` — quote literal `"!important"`), and invalid UTF-8 strings
- Non-boolean constraint flags: `fields[].required`, `fields[].unique`, and `indices[].unique` accept only booleans or `"true"`/`"false"` (not `yes`, `on`, or `1`)
- Numbers in quotes or in words: `fields[].min` and `fields[].max`, `max_list_limit`, a block's `level` and `limit`, and a seed's `count` and `weights` take a plain number (`200`, not `"200"`). All but `min` and `max` must be whole numbers
- A field whose `min` and `max` no value fits, such as `min: 10` with `max: 3`, or a negative `max` on a string: they bound the length of a string or text field, and the value of a number

`gofastr validate` also refuses a string or text field whose `pattern` is not a Go regular expression, such as one with a look-ahead (`(?=...)`): the app would refuse every value of that field.

Quote hex/octal-looking string values (for example `values: ["0x01", "0x02"]`) so YAML 1.2 does not parse them as integers.

App-spec writers can call `core/yaml.KeyRejectReason` to check a map key, then
`core/yaml.FormatKey` to quote it when needed. Kiln freeze and Pack use the
same rules.

## Top-level structure

Root keys: `app`, `entities`, `screens`, `nav`, `seed`, `endpoints`, `hooks`, `middleware`, `plugins`, and `helpers`.

```yaml
app:
  name: Notes
  description: Fast team notes.
  base_url: https://notes.example     # sitemap fallback; APP_BASE_URL wins
  module: example.com/notes
  api_prefix: api                     # default "api"; set "" for bare entity paths
  db:
    driver: sqlite
    url: file:notes.db
  auth:
    enabled: true
  admin:
    enabled: true
    path: /admin
    role: admin
  theme:
    primary: "#2563eb"
    font_heading: Bricolage Grotesque
    font_body: Inter
    dark:
      background: "#0b0f19"
      surface: "#111827"
```

### Database

`app.db.driver` is `sqlite` or `postgres`. Leave it out and a `postgres://` or
`postgresql://` `app.db.url` picks Postgres; anything else picks SQLite. The
generated app, its e2e tests and `gofastr migrate generate` all read it this
way. Name the driver when the URL does not show the engine, as with
`url: ${DATABASE_URL}`. A Postgres keyword string
(`host=db dbname=notes`) with no driver is refused. `DB_DRIVER` and
`DATABASE_URL` replace both values when the app starts.

### Public address

Set `APP_BASE_URL` to the public origin on the deployed server. The sitemap and
the MCP manifest and server card use it. `app.base_url` is only the sitemap's
fallback: without `APP_BASE_URL`, the MCP address comes from the request, which
reads `http://` behind a proxy that ends TLS. See
[Base URL and proxy trust](agent-ready.md).

### API prefix and route ownership

- `app.api_prefix` defaults to `"api"`, mounting entity JSON APIs at `/api/<table>` so bare `/<table>` paths stay free for HTML screens. MCP tools, OpenAPI, and generated `entityui` screens follow the prefix automatically. The prefix is cleaned the way the framework mounts it, so `v1/api`, `/v1/api/`, `v1//api` and `./v1/api` all mount at `/v1/api`, and generated screens, the PWA deny list and the route checks use that one path.
- `app.static_dir` names a directory the app serves as static files. `gofastr validate` refuses the app root or a directory above it, a directory the generator writes Go into or `app.output_dir`, one holding the SQLite file, and any path with a directory whose name starts with a dot, such as `.git`.
- With `app.auth.enabled: true`, screens cannot claim `{base_path}/me` (default `/auth/me`) because the auth JSON API owns that `GET` route.

### Theme and self-hosted fonts

`app.theme` accepts canonical color tokens (`primary`, `primary-fg`, `secondary`, `background`, `surface`, `surface-soft`, `text`, `text-muted`, `text-subtle`, `border`, `border-strong`, `accent`, `success`, `warning`, `danger`, `info`) plus `font_heading`, `font_body`, and `font_display`.

- `app.theme.dark` overlays GoFastr's built-in dark palette (`framework/ui/theme`); include matching `-fg` tokens whenever you change a fill like `primary` or `danger`.
- **Fonts are self-hosted:** because generated apps ship a strict `default-src 'self'` CSP, `gofastr generate app` downloads each named font's `.woff2` subset into `static/fonts/<slug>.woff2` and emits local `@font-face` rules. When offline, generation still succeeds and logs the exact `.woff2` files to supply manually.

## Entities and composite keys

`entities:` mirrors `framework.EntityConfig` in [Entity declarations](entity-declarations.md), including `search_fields`, `states`, and `display`:

```yaml
entities:
  - name: invoices
    crud: true
    search_fields: [number]
    fields:
      - name: number
        type: string
        required: true
      - name: amount
        type: decimal
        required: true
      - name: status
        type: enum
        values: [draft, open, paid, void]
        default: draft
      - name: paid_on
        type: date
    states:
      field: status
      initial: [draft]
      transitions:
        - key: mark_paid
          label: Mark paid
          from: [open]
          to: paid
          stamp: paid_on
          variant: primary
    display:
      singular: Invoice
      plural: Invoices
      title_fields: [number]
      columns: [number, amount, status]
      facets: [status]
      form:
        main:
          - row: [number, amount]
          - section: dates
            items: [paid_on]
        side: [status]
```

Each entry in `indices` accepts only `name`, `columns`, and `unique`. Keep expression indexes such as `lower(email)` in Go. If `gofastr pack` encounters one, it stops and names the index because YAML cannot preserve the expression.

### Composite keys (`primary_key:`)

Set `primary_key:` to a YAML list—one column name for a custom single key (such as `primary_key: [code]`) or multiple column names for a composite primary key:

```yaml
entities:
  - name: enrollments
    crud: true
    primary_key: [student_id, course_id]
    fields:
      - name: student_id
        type: string
        required: true
      - name: course_id
        type: string
        required: true
      - name: grade
        type: string
```

A relation to a composite-keyed entity names one foreign-key column per key column, in key order:

```yaml
  - name: lines
    crud: true
    fields:
      - name: order_store
        type: string
      - name: order_no
        type: int
      - name: sku
        type: string
    relations:
      - type: belongs_to
        name: order
        entity: orders
        foreign_key: [order_store, order_no]
```

Single-column and composite keys follow the rules in [Record ids](entity-declarations.md#record-ids) and [Relations and composite keys](entity-declarations.md#relations-and-composite-keys).

## Screens and blocks

Each entry in `screens:` defines a server-rendered page with a `name`, `route`, `title`, optional auth/role gate, and `body:` blocks:

```yaml
screens:
  - name: home
    route: /
    title: Notes
    body:
      - type: heading
        level: 1
        text: My Notes
      - kind: entity_list
        entity: notes
        fields: [title, status]
        limit: 20
        create: true
```

Common catalog blocks include plain links, pricing tiers, and data-bound dashboard widgets:

```yaml
- type: link
  href: /docs
```

```yaml
- kind: pricing
  props:
    plans:
      - name: Starter
        price: "29"
        period: month
        description: For small teams
        features: [Shared workspace, Email support]
        cta_text: Start
        cta_href: /signup
        featured: true
```

```yaml
- kind: stat_card
  props:
    label: Monthly revenue
    source:
      entity: customers
      agg: sum
      field: mrr
- kind: bar_chart
  props:
    source:
      entity: customers
      group_by: status
```

Block rules enforced at generation time:
- HTML boolean props use presence semantics (`true` emits `disabled`/`checked`/`required`/`multiple`; `false` omits them). ARIA and `data-*` booleans remain strings.
- Renderer-owned attributes are case-sensitive (`ID` or `Class` cannot override `id` or `class`).
- Links render `text` before child blocks. Generation rejects images without `src`, fieldsets without `legend`, text-only labels without `for`, and node-rendered links without text, children, or an accessible name (`aria-label` / `aria-labelledby`).
- `entity_list` uses the entity's `display.facets` for one-click filters (the old block-level `filters:` key is rejected).

### Generated screen files

By default, `gofastr generate app` writes a flat `package main` at the module root (or `--out=<dir>` / `app.output_dir`):

- `main.go` — entrypoint and server startup; `main` calls `framework.MainFunc(buildApp)`, so the built binary also runs `./app migrate`, and `buildApp` holds the setup ([deploy](deploy.md#running-migrations-from-the-app-binary))
- `app.go` — `RegisterGenerated` wiring (DB, auth, theme, admin, entityui); it returns the auth battery's setup error, and `buildApp` returns it to `framework.MainFunc`
- `screens_register.go` — mounts every screen in declaration order
- `screen_<name>.go` — one file per screen; screens bound to an entity share `screen_<entity>_crud.go`. `gofastr validate` warns about a screen named like a test or a system, such as `smoke_test` or `maintenance_windows`: Go leaves such a file out of other builds, where the page answers 404
- `entities/` — one `<entity>.go` per entity plus `register.go` and `events.go`. Go builds a file such as `user_windows.go` on one system only and `notes_test.go` only in tests, so an entity with a name like that gets `user_windows_.go`
- `extensions.go` — always written; holds the `entityui` extensions you add beside the generated screens
- `stubs.go` — written when the spec declares hooks, middleware, plugins, helpers, or a seed. Endpoint handlers go in the file each endpoint names

## Seed data (`seed:`)

The generated app inserts a `seed:` block's rows the first time it starts with an empty table, through the same checks as a create request. A table is empty when it holds no row at all: soft-deleted rows and the rows a `read_scope` hides count, so a start never seeds over them. One refused row stops the start, so `gofastr validate` refuses such a row first, naming the entity and the field. Each entity's rows are written in one transaction, so a start that stops partway leaves none of them and the next start tries again. A `before_create` hook of yours that reads through the app's own database does not see the rows before it in that transaction.

```yaml
seed:
  - entity: plans
    rows:
      - name: Team
        price: "29"
  - entity: tickets
    count: 40
    weights:
      status:
        open: 3
        closed: 1
```

- `rows:` are written by hand. Each row sets every required field that has no default. An entity's state field that a row leaves out starts at the first of its `initial` values. A `null` counts as no value, even where the field has a default. A unique value appears once, compared as the app stores it: the decimals `1` and `"1.0"` are one value, and so are two timestamps that name one moment. `min` and `max` hold for a whole number in quotes too. An `image` or `file` value is an `http` or `https` URL with no `..` in it, since a seed uploads nothing. On SQLite a decimal with a fraction has at most 15 significant digits.
- A relation names a row that is seeded before it, by a value the row holds: `plan_id: "@plans.name=Team"`. The app puts that row's id in its place. A read-only field holds its default there, whatever the row says, unless it is the entity's state field or a stamp of it; a hidden field finds no row. A plain key value works too, when the other entity declares its own `primary_key`. It does not for the generated `id`: the app gives each row an id of its own, whatever the row says. `gofastr validate` refuses a value that no earlier row holds, unless a hook on that entity or an `after_create` hook may supply the row.
- A relation cannot name a row the target's `read_scope` hides, by value or by id: the seed runs without a signed-in user, so the app refuses the row, and `gofastr validate` names the hidden row and the filter. When the app seeds as its admin (see `owner_field` below), a `read_scope` without `unrestricted` hides nothing; one with `unrestricted` still does, since the seed holds no permission.
- `count:` generates that many rows. Text, numbers and enums stay inside the field's `min` and `max`, and a unique field gets a different value on each row. An optional field that no generated value fits (a `pattern`, or a unique field with no values left) stays blank.
- `count:` fills no relation, date, timestamp, JSON or file field. If one is required and has no default, write `rows:` instead.
- Rows of an entity with an `owner_field` belong to the admin the app creates, so seeding one needs `app.auth.enabled: true`, `app.admin.seed_email` and `app.admin.seed_password`.
- An entity with a `before_create` hook is not checked for missing or repeated values, since the hook may set them.

## Custom endpoints (`endpoints:`)

Declare non-CRUD routes under the top-level `endpoints:` list (entity-nested `endpoints:` keys are rejected) to wire custom entity routes, OpenAPI entries, and optional MCP tools. Paths must be relative to the entity (no leading `/`), and `entity` and `handler` are required:

```yaml
endpoints:
  - name: publish_digest
    entity: digests
    method: POST
    path: publish
    handler: entities/digests_endpoints.go#PublishDigest
    description: Publish the current digest draft.
    mcp: true
```

Allowed keys per endpoint: `name`, `entity`, `method`, `path`, `handler`, `description`, `mcp`, `public`, and `hints`. The handler's file is one of its own: `entities/<entity>.go` belongs to the generator and is refused. `gofastr validate` warns about a file Go builds on one system only, such as `entities/refund_windows.go`, since the app does not build on the others. See [Custom endpoints](endpoints.md) for implementing the handler, configuring `MCPGate`, and setting MCP tool hints.

## Additive generation (`--add`)

To scaffold new entities, screens, or endpoints into an app you have already edited, pass `--add` with a partial YAML file containing the additions:

```bash
gofastr generate app new-billing.yml --add
```

`--add` merges new `endpoints:` into `gofastr.settings.yml`, writes new entity/screen files, and rebuilds derived generated files without clobbering your existing hand-edited files. It refuses when it cannot read an existing entity declaration back, rather than treating the project as empty. That happens with any entity setting [`gofastr pack`](cli.md) cannot read: a value held in your own constant or variable (`OwnerField: ownerColumn`), an expression, a helper or method call other than `boolPtr(false)` and bounds like `floatPtr(80)`, `CRUD: &off` instead of `boolPtr(false)`, unnamed fields, or a field key the spec cannot hold, such as `WireName`. The error names the entity, the setting, and the file, line and column. Fix the declaration, or generate the new pieces into a scratch directory, with the existing entities they reference so the spec validates, and copy only the new code in.

An added screen renders against the project it joins: the project's API prefix, auth base path, login route, app home and app layout, read off its generated source. `--add` refuses a screen that would mount through a helper no Go file in the project declares: a gated screen (`access.auth`) in a project with no gated screen yet, which has no `authPolicy`, or a `layout: marketing` screen in a project with no marketing screen. Generate the app spec with the screen in it into a scratch directory, copy the helper and its imports from that `app.go` into yours, then retry `--add`. A signup or login screen added to a project without one gets no signed-in redirect, since that project's `app.go` has no `guestPolicy`.

If `--add` reports that the project declares no `invalidateScreensOnWrite`, generate the full app in a scratch directory. Copy that helper and its imports into your existing `screens_register.go`, then retry `--add`.

Older apps with aggregated `entities/register.go` or `screens.go` layouts
cannot be extended by `--add`. Add the entity or screen and its registration
directly in the owned Go source, or generate the additions, with the existing entities they reference, into a scratch
directory and copy only the declarations and registration calls you need.
The same approach applies when an existing owned screen file needs a new
screen declaration; edit an existing screen and registration directly to
resolve a route collision. `gofastr pack` is a lossy snapshot and must not
be used as an edit/regenerate sync loop over an owned app.

When a project still has `entities/user_windows.go` from an earlier release,
`--add` keeps that file and asks you to rename it to
`entities/user_windows_.go`; `--force` replaces it.

## Quick scaffolds (`generate entity`/`screen`)

For small additions in an app-spec project without editing YAML, scaffold a single entity or screen directly from the CLI (`generate screen` also works after `gofastr init`; `generate entity` requires the app-spec layout; supported flags: `--out`, `--dry-run`, `--json`, and `--from-a11y=<file>` on `screen`):

```bash
gofastr generate entity invoices
gofastr generate screen reports
```

`generate screen` also works after `gofastr init`, with or without the sample
entity. It creates `screen_<name>.go` and inserts one `site.Register` call
before the starter's UI host mount in `main.go`. If the mount is ambiguous
or an existing registration uses a nonliteral route or a direct
`RegisterScreen` call, the CLI generates the screen without changing `main.go`. Check for route conflicts before adding
the suggested line. With `--json`, the line is in `manual_registration` and
`updated` is empty when the screen still needs wiring.
Existing screen files and detected route collisions are refused. Use
`--dry-run` to see which files would change. If another screen generator
is writing in the same project, retry after it finishes. Add navigation
links separately. `generate entity` and `generate app --add` still require
the app-spec layout, even after you generate a screen in an init project.

## Common mistakes

- **Using inline YAML maps (`{name: title, type: string}`):** `core/yaml` rejects flow maps. Write indented `key: value` blocks instead.
- **Re-running `gofastr generate app --force` after editing Go files:** `--force` discards your edits. Edit the Go directly, or use `--add` / `gofastr generate entity` for new pieces.
- **Mounting a screen at `/auth/me` when `app.auth.enabled: true`:** that route is reserved by the auth JSON API.
- **Setting `filters:` on an `entity_list` block:** moved to `display.facets` on the entity.
- **Setting `api_prefix: ""` and reusing an entity's path for a screen:** the CRUD API and screen will collide. Keep the default `/api` prefix whenever entities and screens share names.
- **Forgetting `app.theme.dark.primary-fg` when overriding `app.theme.dark.primary`:** dark fills inherit the light ink color unless you specify the matching `-fg` token.
