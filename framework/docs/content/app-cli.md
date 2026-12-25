# Ship your API as a CLI

`gofastr generate cli` turns your app's HTTP API into a standalone, stdlib-only Go CLI (`cmd/<binary>/`) that customers install and authenticate against with scoped API tokens.

```bash
gofastr generate cli
go build ./cmd/myapp
```

It reads entities directly from `entities/*.go` (no YAML required) and imports your generated `entities/client`. Distribute binaries to customers with `go install` or cross-compiled archives + install scripts via `gofastr release` (see [Release](release.md)).

## Customer experience

```bash
myapp login --url https://app.example.com --with-token
myapp posts list --status published --sort -created_at -o table
myapp posts get 42
myapp posts create --title "Hello" --views 3
myapp posts patch 42 --published=false
myapp posts batch-create --json @rows.json
myapp posts watch                          # live SSE feed, JSON lines
```

Built-in conventions:
- **Subcommands per entity:** `list`, `get`, `create`, `update`, `patch`, `delete`, `batch-create`, `batch-update`, `batch-delete`, `watch`, plus custom endpoints from `gofastr.settings.yml` in kebab case.
- **Presence-faithful flags:** `--published=false` sends `false` explicitly; `--json` accepts inline JSON, `@file`, or `-` (stdin); `Image`/`File` fields accept file paths (or `-`) as multipart uploads.
- **Output modes:** `-o json` (default, exact numeric precision) or `-o table` (aligned, stripped of terminal control/bidi characters). With `--fields`, the table has only the columns the server answered with: the ones you asked for, the key and the required fields. A table of a `--cursor` list ends with the next cursor, or with `last page`.
- **Connection precedence:** `--url` → `<BINARY>_URL` / `<BINARY>_TOKEN` env vars → `login` config (`0600` in `os.UserConfigDir()`). Stored tokens are only sent to the exact origin logged into; there is intentionally no `--token` CLI flag (avoiding `ps` leaks).
- **Exit codes:** `0` success, `1` API/transport error, `2` usage, `4` auth failure (`401`/`403`).

`watch` prints one JSON line per event, with `event` and `data` fields. It compacts JSON payloads onto one line without changing their values. Other payloads are JSON strings, including `""` for an empty payload. JSON output, including `watch`, `get`, and `list -o json`, escapes DEL (U+007F) and C1 controls (U+0080–U+009F) without changing decoded values.

## Auth: scoped API tokens

Wire `auth.TokenMiddleware`, `auth.NewTokensPlugin`, and `auth.RequireAPIScopes("/api")` on your server so users can mint scoped `gfsk_...` bearer tokens (`POST /auth/tokens`) and log in via `echo "$TOKEN" | myapp login --url ... --with-token`. Bearer requests bypass CSRF by design (see [Auth](auth.md#service-accounts--scoped-api-tokens)).

## Filtering what gets generated

```bash
gofastr generate cli --only=posts,comments
gofastr generate cli --exclude=audit_logs
gofastr generate cli --verbs='posts=list,get;comments=*'
gofastr generate cli --binary=myapp --api-prefix=api
```

### From an OpenAPI 3 document (no entities)

```bash
gofastr generate cli --from-openapi openapi.json --binary=barc
```

Generates a self-contained CLI (with its own `internal/client`) directly from OpenAPI 3.x `operationId`s, scalar and string-array parameters, JSON/binary bodies, and bearer/header `apiKey` security schemes.

Each parameter becomes a flag. A parameter named after a flag the CLI keeps for itself (`url`, `token`, `o`, `json`, `file`, `help`, `h`, `with-token`) is refused. In a GoFastr app this includes the keys you list in `AllowedFilterParams`. Rename the parameter in the API or, if other clients already use it, delete it from the saved document: the CLI is then generated without that flag.

An answer the document declares as something other than JSON, such as `text/csv` or `image/png`, goes to stdout as it arrives and may have any size: `pets export > pets.csv`. If the connection breaks off, the command exits 1. Every other answer may be at most 1 MiB, so declare the media type of a large download in the document.

A JSON body field gets no flag when its name is one of those, when a parameter already has that flag, or when it holds a list or an object. The command's help lists these fields. Pass the whole body with `--json` to set them. `--url` always names the server: on an operation whose body has a `url` field, the command refuses `--url` without `--json`, so a call such as `create-hook --url https://example.com/hook` does not send your token there.

Operations pretty-print JSON responses even if the server capitalizes the `Content-Type` (for example, `Application/JSON` or `application/problem+JSON`). Other bodies are written as received.

The standalone CLI emits the normalizer from `core/mediatype.StandaloneFold` so the generated program needs no framework import.

## Extending and regenerating

- `*.gen.go` files are regenerated on every run and carry `//gofastr:generated` markers.
- **`custom.go` is yours:** created once and never overwritten. Override or add commands in `customCommands()`, customize the HTTP client in `configureClient(c *client.Client)`, or call custom routes via `Do(...)`.

### Keeping it current

Add a `cli` generator entry to [`gofastr.settings.yml`](settings.md) so `gofastr generate` and `gofastr build` keep the CLI synchronized automatically:

```yaml
codegen:
  generators:
    - name: cli
      output: cmd/myapp
      config:
        binary: myapp
        api_prefix: api
        only: [posts, comments]
        verbs:
          posts: [list, get]
          comments: ["*"]
```

For an OpenAPI-driven CLI, set `from_openapi: openapi.json` (a local repo file, never a URL during builds).

## Common mistakes

- **Mismatched `--api-prefix`:** baked into the CLI at generation time; if it differs from `AppConfig.APIPrefix`, every request 404s. The prefix, like the path of an OpenAPI document's `servers[0].url`, is cleaned the way the framework mounts it, so `v1//api` and `./v1/api` both call `/v1/api`.
- **Forgetting `auth.TokenMiddleware` or `auth.RequireAPIScopes("/api")`:** without `TokenMiddleware`, bearer tokens get `401` (exit 4); without `RequireAPIScopes`, token scopes are not enforced.
- **Editing `*.gen.go` directly:** regenerated on the next run. Put overrides in `custom.go`.
- **Writing `--published false` instead of `--published=false`:** Go's `flag` package treats space-separated `false` as a positional argument and exits 2.
