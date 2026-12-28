# Generated SDKs (Go and JavaScript/TypeScript)

`gofastr generate sdk` emits typed, zero-dependency Go and JavaScript/TypeScript client libraries from your app's entities (or from any OpenAPI 3 document), plus optional live SDK reference pages hosted by your app.

```bash
gofastr generate sdk                          # from entities/*.go
gofastr generate sdk --from-openapi api.json  # from an OpenAPI 3 document
```

## What gets generated

- **Go SDK:** stdlib-only client (`net/http`, `encoding/json`) with typed structs, request options, pointer-based patch payloads (so explicit zero values serialize properly), pagination helpers, batch operations, custom endpoints, and SSE event watchers. A typed call that returns an error also returns its type's zero value, never the fields decoded before a failure.
- **JavaScript / TypeScript SDK:** fetch-based client with `.d.ts` type definitions, matching the mount's JSON wire casing (camelCase by default, decimals as strings, files/images as URLs).

Wire format rules match [Entity declarations](entity-declarations.md): `Hidden` fields are omitted, `ReadOnly` fields appear only on read structs, and `States`-managed fields are omitted from patch structs.

Integer fields, including declared integer entity IDs, use `number | string` in TypeScript. The generated JavaScript JSON reader preserves integer tokens outside the safe range (−(2^53 − 1) through 2^53 − 1) as decimal strings; pass those strings back unchanged in path/query ID arguments or GoFastr entity write payloads. Safe integers remain numbers. OpenAPI-generated JavaScript SDKs serialize JSON request bodies with `JSON.stringify`, so string-preserved unsafe integers are sent as JSON strings rather than raw JSON number tokens and may be rejected by strict OpenAPI integer schemas. The Go client keeps declared integer IDs as `int`; generated declarations are not narrowed to TypeScript `number`.

For OpenAPI schemas, nullable scalar responses and nullable scalar or object collection members use Go pointers, so `null` remains distinct from zero values. TypeScript includes `null` in the types of nullable array items and dictionary values.

When you publish a partial SDK using `--only`, the SDK docs site chooses
a quickstart example from the entities in the download manifest. The site
shows runnable Go and JavaScript examples only for published clients.
Reference pages for other entities still show how to call the API with curl.

## Watching entity events

The generated Go `Watch<Entity>` and JavaScript `client.<entity>.watch` methods ignore one leading UTF-8 BOM and accept LF, CRLF, or lone CR as a line ending. A field's value starts after its first colon, with at most one leading ASCII space removed. A bare field name has an empty value.

The watchers join data fields with LF. A frame with only an empty `data:` or bare `data` field delivers an empty payload; a frame without a data field does not invoke the callback. The 1 MiB event data cap counts the joined payload bytes, not the field prefixes or line endings. A single field can carry exactly 1 MiB of data; going over reports an event data error.

Go passes the resulting bytes to the callback. JavaScript replaces an incomplete UTF-8 sequence at an SSE line boundary with U+FFFD, then parses JSON when possible and otherwise passes the text, including the empty string. Regenerate with `gofastr generate sdk` to update an existing SDK.

The generated [CLI's `watch` command](app-cli.md#customer-experience) writes one JSON line per event. It compacts JSON payloads, writes other payloads as JSON strings, and escapes DEL and C1 controls without changing decoded values.

## Typed repositories

For server-side Go code that wants to call your own app through the exact same typed interface without spinning up a network socket, the generated Go SDK includes local repository constructors backed by `app.InProcessHandler()`:

- Requests flow through the router, middleware, hooks, owner scoping, and validation in memory with zero TCP overhead.
- Identity comes from `r.Context()` (via `handler.SetUser` / tenant context), and `InProcessHandler()` refuses requests carrying cookies or bearer headers so callers cannot spoof HTTP credentials internally.

Use remote HTTP repositories for external services and CLIs, and local repositories for in-process workers, tests, and native desktop/mobile hosts (see [Application hosts](application-hosts.md)).

## Keeping the SDK in sync

Add an `sdk` entry under `codegen.generators` in [`gofastr.settings.yml`](settings.md) so `gofastr generate` and `gofastr build` regenerate the client automatically whenever entities change:

```yaml
version: 1
codegen:
  output: gen
  generators:
    - name: sdk
      output: sdk
```

For an OpenAPI-driven SDK, set `from_openapi: openapi.json` in the generator config (a local file in the repo, never a remote URL during builds).

### Drift detection

Both the generator and the hosted SDK docs site compute `framework/sdk.SchemaHash` over the covered entities. When the manifest hash disagrees with the live registry, the site logs a warning and shows a drift banner while keeping downloads working. The site caches the first check per mount — regenerate with `gofastr generate sdk` and redeploy or remount the site to check the new artifacts.

Artifacts with a missing or unreadable manifest, or a different manifest `schemaVersion`, show an "unknown provenance" banner (`gofastrVersion` records the generator version for display).

`framework/sdk.PackZip` accepts slash-separated relative prefixes and entry paths. It rejects backslashes, NUL bytes, and colons in the first path segment.

### Static export

SDK docs pages export through `App.ExportStatic` like any screen. Because the live download route serves the Go archive as `go.zip` while the generator writes `sdk-go.zip` in `dist/`, stage the files under their public names first:

```sh
mkdir -p gen/sdk/export
cp gen/sdk/dist/sdk-go.zip gen/sdk/export/go.zip
cp gen/sdk/dist/client.js gen/sdk/dist/client.d.ts gen/sdk/dist/manifest.json gen/sdk/export/
```

Then mount the staged directory on the static builder:

```go
b := &static.Builder{Host: host, OutDir: out,
	ExtraDirs: map[string]fs.FS{"/docs/api/sdk": os.DirFS("gen/sdk/export")}}
```

## Authentication

Generated clients authenticate with `Authorization: Bearer <token>` (matching `auth.TokenMiddleware` and scoped API tokens from `auth.NewTokensPlugin`) or custom headers configured on the client. The Go SDKs and both generated JS clients refuse redirects (`redirect: "manual"` in client.js, on every call and on the event stream `watch()` opens) so a token is never forwarded to another host: a 3xx answer throws `ApiError`, with status 0 in a browser, which hides the redirect's status.

## Common mistakes

- **Editing generated SDK files by hand:** `gofastr generate` overwrites derived files. Wrap the generated client or add helpers in a separate file.
- **Mismatched `APIPrefix`:** know the three defaults: a handwritten `framework.NewApp()` mounts entity routes at the root (`""`) unless you pass `WithAPIPrefix`, app specs default to `api_prefix: api` (`/api`), and `gofastr generate sdk` uses an explicit `--api-prefix` flag or setting, then the app spec's prefix, and otherwise `""`. The SDK and the `sdkdocs` site (`Config.APIPrefix`) clean the prefix the way the framework mounts it, so `v1/api`, `/v1/api/`, `v1//api` and `./v1/api` all call `/v1/api`. Pass a remote client base URL that includes whatever prefix your server mounts (or match `--api-prefix`), or every request will 404.
- **Passing `InProcessHandler()` to `http.ListenAndServe`:** `InProcessHandler()` is strictly for trusted in-process Go calls; use `app.Start` or `app.Serve` for network traffic.
- **Passing an empty id to client.js:** a path value of `""`, `"."` or `".."` throws a `TypeError` and nothing is sent. A browser reads `/orgs/a/members/..` as `/orgs/a/`, so the call would reach the parent.
- **Expecting `Hidden` fields in SDK structs:** hidden columns are never exposed on the wire or in generated clients.
