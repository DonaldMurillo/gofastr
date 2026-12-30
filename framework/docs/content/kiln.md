# Kiln: agent-driven build mode (experimental)

> **Experimental:** Kiln is a standalone local dev binary (`cmd/kiln`) for shaping a GoFastr app live with an AI agent. When you graduate, `kiln freeze` writes a standard `gofastr.yml` app spec and you generate plain Go code you own.

Kiln gives an agent a journaled application IR (`.kiln.session.jsonl`). Every accepted tool call replays into a live GoFastr app, migrates SQLite, and refreshes the browser through GoFastr's normal SSR + hydration host (with entity CRUD mounted under `/api/<entity>`).

## Starting Kiln

```bash
# Turnkey agent loop: starts the server and runs the built-in adapter
kiln agent -p "build a small issue tracker"

# Browser panel mode with an adapter (omp, claude-code, pi, codex, auto, or custom command)
kiln serve --agent auto
```

One running Kiln at a time can use a journal. While `kiln serve`, `kiln mcp`,
`kiln acp` or `kiln agent` has it open, it holds a lock on
`.kiln.session.jsonl.lock`, and a second one on the same file exits with an
error. Stop the first, or give the second its own file with
`--journal other.jsonl`. `kiln freeze` only reads, so it works while a Kiln
runs. The lock ends with the process, also when it is killed; the empty
`.lock` file stays and can be ignored by Git along with the journal.

Kiln listens before it says it is ready. If the port is taken, `kiln serve`
exits with code 1: pass another `--addr`. `kiln mcp` and `kiln acp` keep
working over stdio and log that the HTTP server and the panel are off. An
agent set with `--agent` works over HTTP, so it does not start when the port
is taken or `--no-http` is set. An `--addr` that is not `host:port`, an empty
one included, exits with code 2 in every mode.

Default bind: `127.0.0.1:8765` (loopback-only). Important routes:
- `GET /kiln/world` / `GET /kiln/status` — current redacted world IR and status
- `POST /kiln/tool/<name>` — JSON authoring tool dispatch
- `POST /mcp` — Kiln authoring tools over Streamable HTTP MCP (`kiln mcp` speaks stdio; `kiln acp` speaks [ACP](acp.md))
- `POST /mcp/app` — the rebuilt preview app's own entity MCP tools
- `GET /.kiln/events` — journal/rebuild SSE stream

When an HTML fallback is configured, Kiln serves the widget host page for
`GET` and `HEAD` requests if the preview app returns 404, including from a
matched route. The request must have no `Accept` header or list `text/html`
or `*/*`. The fallback does not buffer other route responses or delay their
flushes.

## Authoring tools and safety gates

Agents mutate the app through Kiln's typed tools rather than editing files directly:
- **Config & theme:** `world_get` (masks `jwt_secret`, `seed_password`, and credentialed `db_url`), `set_app_config` (`{"config":{"name":...}}`), `set_theme`, `set_scaffold`.
- **Entities & data:** `add_entity`, `update_entity`, `delete_entity`, `add_field`, `delete_field`, `add_seed` (supports owner scoping via `owner_field`; rejects `multi_tenant: true` because tenant middleware belongs in owned Go).
- **Pages & behavior:** `add_page`, `update_page_element` (optimistic version checks), `delete_page`, `add_hook`, `delete_hook`, `add_route`, `delete_route`. Page nodes use `framework/ui` component kinds and reject `class`, `style`, and `on*` props.
- **Plans & undo:** `propose_plan`, `approve_plan`, `reject_plan`, `undo`, `reset_session`. Destructive deletes and `update_entity` require a single-use approved plan (enforced at both call time and journal replay). `undo` truncates the journal and deterministically rebuilds the preview DB from seeds.

An edit takes the preview database to the tables a reload would create and
keeps the rows, those created through the preview's API included. Changing
an entity's `table` moves its rows, changing a field's type converts the
column, and removing a relation, or the entity it names, removes the foreign
key. If the rows do not fit the new tables, for example because two rows
repeat a value the edit makes unique, Kiln refuses the edit, leaves every
table as it was, and answers with a `validation` error that names the table
and column to change. A field made required, or a required field added while
some row has no value for it, does not become `NOT NULL` in the preview
database until the next reload; the API checks it at once. A relation also
gets no foreign key until then while some row names a record that does not
exist, so that row can still be saved. The package that does this is
`kiln/db`: `Converge` compares the entities before and after an edit, and
`DeferDanglingRelations` leaves out a relation whose entity the world does
not have yet. `MainName` gives a table or index name without a leading
`main.` and refuses one the preview database cannot hold.

`add_entity`, `update_entity`, `add_field` and `delete_field` check the
entity an edit would leave before they apply it. An entity the runtime would
refuse is answered with a `validation` error, or a `conflict` when two names
collide, that names the part to change and says what is allowed: for example
a field type the runtime does not have, an enum without `values`, a default
its own field would refuse, a `pattern` that is not a regular expression, a
table name with a space in it, a relation that names no entity, an index with
no columns, or `search_fields`, `cursor_field` or an index naming a field the
entity does not have, which includes a field `delete_field` is asked to
remove. A clash with another entity or with the rows is answered the same way,
for example an index named like a table, a `many_to_many` whose `through` is an
entity's table without the key columns, or an `id` made an int while rows hold
text ids.
`EntityConfig` in `kiln/render` is what the tools read an entity with: it
returns the `framework.EntityConfig` a world entity becomes.

`set_theme` and `set_app_config` check the theme before they apply it. The
text colour of a filled button needs a contrast of 4.5:1 or more against its
fill: `primary-fg` on `primary` and `danger-fg` on `danger`, in `theme` and in
`theme_dark`. A pair of hex colours below that is answered with a `validation`
error that names the pair and its ratio, and the theme stays as it was. A
colour the call leaves out keeps its default, so send both colours of a pair.

`add_route` rejects a numeric `respond_json` status that is not an integer
from 200 to 999 after JSON decoding. If decoding rounds a number to an integer,
Kiln uses that integer both when adding the route and when serving it. For
example, `200.00000000000000001` decodes to `200`. An omitted or null status
defaults to 200. Use a string for an expression; other types are rejected.
Saved routes still load. Kiln checks their statuses and evaluates string
expressions when a request runs the route.

## API prefix and hook points

`kiln/world` exports the rules the world applies to `api_prefix`, to hooks
and to page blocks, so a tool that reads a world spells them the same way:

- `world.CleanAPIPrefix(prefix)` returns the prefix as the app mounts
  entity CRUD, without the leading slash: `v1//api`, `/v1/api/` and
  `v1/./api` all give `v1/api`. Every app-config write stores the cleaned
  prefix, defaulting to `api`. The preview app, the PWA deny list, the
  page and entity collision checks, and `kiln freeze` all use it.
- `world.HookTypes` maps each hook `when` value to the `hook.HookType` it
  registers on: `before_create`, `after_create`, `before_update`,
  `after_update`, `before_delete`, `after_delete`, `before_list` and
  `after_list`. `add_hook` refuses any other value. `world.HookEvents`
  lists the same names in lifecycle order, and the app spec's hook check
  reads the same table, so a hook that freezes is one `gofastr generate
  app` accepts.
- `world.BlockPropNames` maps each design-system kind to the props the
  preview draws and the names each answers to; the first name set wins.
  `world.BlockProps(node)` returns a node's props under those keys, and
  `world.BlockKind(kind)` returns the spelling the map is keyed by. The
  preview and `kiln freeze` both read them.

## Graduating to owned Go

Freeze the journal into a deterministic `gofastr.yml` (plus lossless `world.json`) and run the one-shot app generator:

```bash
kiln freeze --diff
kiln freeze --dir build
gofastr validate build/gofastr.yml
gofastr generate app build/gofastr.yml --out=app
cd app && go test ./...
```

Notes on freezing:
- `--diff` lists everything the journal changed: entities, pages, navigation, theme, hooks, routes, endpoints, seeds, middleware, plugins, helpers and plans, and the names of the changed `app` settings without their values, because `db_url` and the admin settings can hold a password. Control characters from the journal print as `%xx`, so a field default cannot clear or move the terminal it is read on.
- `--dir` names the directory to write; the default is `build`. An argument that belongs to no flag, as in `kiln freeze myapp`, ends any `kiln` command but `agent` with exit code 2 and changes nothing.
- Credentialed database URLs are replaced with `${DATABASE_URL}` rather than written into `gofastr.yml`.
- `app.json_case` must be camelCase (or empty) to freeze for generated clients.
- Freeze reports map keys with control or invisible characters or invalid UTF-8 before writing any files. Rename the key in the Kiln world and run freeze again.
- Freeze quotes keys with YAML punctuation such as `:` or `#` so the parser reads the original key.
- A page block keeps what `gofastr.yml` can hold, whichever name the page used for a prop (`title` or `heading` on a card, `text` or `description` on a callout). Freeze prints a warning for each part it cannot hold, such as a card's `href` or a callout's children, with the page and block it was on. `world.json` keeps those parts; add them in the generated Go.
- Declarative hooks and entity endpoints graduate as owned Go handler stubs to implement in your generated app.

## Security boundary

Kiln is **local-development only**. Its loopback bind (`127.0.0.1`) and Host/Origin checks are the security boundary, and `.kiln.session.jsonl` is written `0600` (a missing parent directory is created `0700`; an existing one keeps its mode). In browser panel mode, a per-turn working directory is only created when the adapter has a configured directory; the turnkey `kiln agent` path runs in its chosen working directory and inherits the environment. **Neither path is an OS sandbox** (child processes still run with your user's privileges, though they run in their own process group for clean cancel/shutdown). Do not bind `--addr 0.0.0.0` without an external auth and network boundary.

Browser-panel agent turns on Unix keep a process-group holder until the turn finishes. Cancel signals the group immediately; final cleanup kills remaining descendants before reaping the holder, so a completed adapter cannot leave a reusable process-group ID behind for cleanup to signal.

## Common mistakes

- **Passing flat fields to `set_app_config`:** wrap them in `{"config":{"name":"My App",...}}`.
- **Targeting bare `/notes` instead of `/api/notes` in preview forms:** entities mount under `app.api_prefix` (default `/api`).
- **Passing `class`, `style`, or `on*` props on Kiln page nodes:** rejected to enforce the single design system.
- **Treating `world.json` as production code:** graduate via `kiln freeze` → `gofastr generate app` and own the Go files.
- **Binding Kiln to a public network interface:** its mutation tools are unauthenticated local dev endpoints.
