# Core packages

This is a map of the exported `core/*` packages that don't have their own dedicated guide. Each entry explains what the package does, whether you call it directly or through `framework`, and where to start reading (`go doc`).

Most apps touch only `handler`, `router`, `render`, and `config` directly; `framework` composes the rest.

## Request handling

### `core/handler`
- **What:** Typed request handlers (`Handler[I, O]` + `HandlerAdapter`), request binding (`Bind`), strict JSON decoding (`DecodeStrict`, `UnmarshalStrict`, `CheckTopLevelKeys`, `CheckUTF8`), structured `*Error` / `WriteError` with the envelope builders `ErrorBody` and `ErrorStatus`, redirect-target helpers (`IsSafeRelativePath`, `SafeRelativePathOr`, `WithQuery`), and context identity accessors (`SetUser`, `GetUser`, `SetTenant`, `SetRequestID`).
- **Use:** Direct. Start at `core/handler/handler.go` (`HandlerAdapter`).
- **Key contracts:**
  - `Bind` applies `header` → `query` → `path` → JSON body (1 MiB cap; returns `413` over cap), including promoted fields on embedded structs and any `encoding.TextUnmarshaler`. Empty query/header values (`?q=`) are treated as absent unless tagged `,empty` (`query:"q,empty"`). A field that only a `header`, `query` or `path` tag names is never read from the body: a body key spelling its Go name, in any case, is an unknown key (`400`), also inside an embedded or nested struct, a list or a map. Add a `json` tag beside the source tag to let the body replace that field.
  - Strict JSON decoding refuses duplicate keys, case-folded keys (`FoldJSONKey`), unknown struct fields, trailing data, and invalid UTF-8 with `400` and clean JSON-path messages (never leaking Go struct names). Pass `handler.UseNumber()` to preserve integers past 2^53.
  - `WriteError` answers the flat envelope `{"code","error","reason","success":false}`, plus `fields` and `field_reasons` when there are violations. `ErrorBody(code, text, reason)` builds that body (`reason` left out when empty) and `ErrorStatus(code)` sends any code outside 400-599 as 500; the auth battery, the CRUD routes and the admin's ops posts build their errors with the same two functions.
  - `Respond` buffers JSON before writing headers (encoding errors return `500`, never a partial `200`). Returning `nil` or a nil pointer answers `204 No Content`; a nil slice/map answers `200 null`.
  - `IsSafeRelativePath` rejects `.` and `..` segments in the percent-decoded path. Use the final rooted path (for example, `/reports` instead of `/drafts/../reports`). Dots in filenames, queries, and fragments aren't path segments.
  - `WithQuery` edits query parameters before any `#fragment` and keeps the fragment intact; it re-encodes the query via `url.Values.Encode` (sorting keys and dropping pairs `url.ParseQuery` rejects, including malformed percent-escapes and `;`-separated pairs).

### `core/router`
- **What:** Method-based HTTP router over Go 1.22's `http.ServeMux` (`METHOD /pattern` with `{id}` captures), route groups (`Group`, `Prefix`, `Root`, `ResourceGroup` / `RouteResource`), middleware chaining (`Use` outside-in, `UseInner` innermost), `ValidatePattern`, and sanitized path params (`Param`, `SanitizePathParam`).
- **Use:** Direct via `app.Router()`. Start at `core/router/router.go` (`Router`). `Router.Match(req)` returns the route a request would reach, and its handler, without serving it. It runs the `PreRoute` hook, and says where a redirect leads and which methods the path takes.
- **Key contracts:** `Param` cuts the value at the first CR, LF, NUL, backslash, decoded `/` or `.`/`..` segment, and panics if the matched pattern declares no wildcard of that name (`handler.Bind` leaves undeclared `path` tags zero so one input struct can serve both `POST /users` and `PUT /users/{id}`). `SetRegistrationOwner` captures ownership when registering middleware and fallback handlers. Disabled owners yield to the next handler on each request, including cached chains. Pre-chain hooks (`SetRouteGate`, `SetServeHook`, `PreRoute`) recover panics themselves since `Recovery` middleware hasn't run yet.

### `core/middleware`
- **What:** Standard HTTP middleware primitives (`Pipeline`, `CORSConfig`, `CSRFConfig`, `SecurityHeadersConfig`, `RateLimitConfig`, `IdempotencyConfig`, `Metrics`, `MetricsHandler`, `RouteTimeout`, `GetRequestID`, `SpanFromRequest`).
- **Use:** `framework.NewApp` wires recovery, request IDs, and security headers by default; `CORSConfig`, `CSRFConfig`, `RateLimitConfig`, and `IdempotencyConfig` are opt-in controls configured on the app or custom routers. See [security.md](security.md), [rate-limit.md](rate-limit.md), [idempotency.md](idempotency.md), and [observability.md](observability.md). Start at `core/middleware/middleware.go` (`Pipeline`).

### `core/cache`
- **What:** In-memory and Redis caches with concurrent load sharing.
- **Use:** Call `GetOrSet` from an existing handler. See [cache](cache.md) for limits and lifecycle management.

### `core/mediatype`
- **What:** Case-insensitive media-type checks for HTTP headers.
- **Use:** Direct when checking an `Accept` or `Content-Type` header. `Fold` lowercases the value without validating it or removing parameters.
- **Key contracts:** `AcceptsAny` compares an `Accept` field to lowercase media types without ranking parameters or honoring quoted commas. `AcceptsAnyHeader` applies that same check to every nonblank `Accept` field line and reports both whether a type matched and whether any nonblank line was present. Auth session redirects and Kiln's live HTML fallback use this check. `AcceptRanges` splits the field on commas outside quoted parameters.

### `core/bodylimit`
- **What:** Standard inbound JSON request body cap (`MaxJSONBodyBytes`) and `http.MaxBytesError` refusal mapping (`TooLarge`, `TooLargeRefusal`, `ReadRefusal`, `FormRefusal`, `DecodeRefusal`) returning the canonical HTTP status and `core/i18n` phrase.
- **Use:** Direct or indirect (shared by `core/handler`, `core/mcp`, `core/a2a`, `framework/crud`, `framework/entityui`, `framework/uihost`, `battery/auth`, `battery/webhook`, `battery/admin`, `battery/semantic`, and `battery/desktop`). Start at `core/bodylimit/bodylimit.go` (`go doc github.com/DonaldMurillo/gofastr/core/bodylimit`).

## Real-time

### `core/stream`
- **What:** SSE (`SSEWriter`, `SSEBroker`), RFC 6455 WebSockets (`Upgrade`, `CheckUpgradeRequest`, `WebSocketConn`, `Hub`, `WithUpgradeHook`), `ChunkedWriter`, and sequenced-reconnect `StateChannel` (`SnapshotSource`, `CloseOnOverflow`).
- **Use:** Direct when adding custom SSE/WebSocket endpoints; `battery/rtc` builds on `StateChannel`. Start at `core/stream/sse_broker.go` (`SSEBroker`). A custom stream that caps streams per caller seats them with `AdmitSeat`, or with `AdmitSeatFunc` when evicting the oldest stream must do more than close a channel; `SeatCap` gives the cap either applies (16 for 0, none when negative).
- Call `SSEWriter.Flush` to send the SSE headers and open the stream before the first event is ready.
- **Key contracts:**
  - `SSEWriter` defaults `Cache-Control` and `Connection` only when absent. It preserves a valid `text/event-stream` content type, including any parameters, and sets `Content-Type: text/event-stream` otherwise.
  - `WebSocketConn` validates UTF-8 on both reads (`1007`) and text writes (`Write`/`WriteString` return `stream.ErrInvalidUTF8`; use `WriteBinary` / `Hub.BroadcastBinary` for arbitrary bytes), enforces `ReadLimit` (`1009`) and `MaxControlFramesPerSecond` (`1008`), drains queued writes on `Close`, and supports `CloseWithStatus(code, reason)`. A negative `WSConfig.PongTimeout` disables pong expiry and checks activity every quarter of `ReadIdleTimeout` (10ms floor). `CheckUpgradeRequest` requires one `Sec-WebSocket-Version: 13` line and one 24-character strict base64 `Sec-WebSocket-Key`, and a reserved opcode, a misordered continuation or a fragment chain past `ReadLimit` is refused on the frame header, before its payload is read.
  - `stream.NewStateChannel(source)` builds one over your `SnapshotSource`; start `Run()` in a goroutine, then hand each upgraded socket to `Connect(role, conn)`.
  - `StateChannel` hydrates reconnecting clients with a role-filtered snapshot (`SnapshotFor` + `FilterEvent`) and strictly monotonic sequences paired with `__gofastr.createSequencedReducer`.

### `core/fanout`
- **What:** Lossy, best-effort pub/sub (`Fanout` interface: `Publish`/`Subscribe`) for cross-replica real-time fan-out, with an in-process default, a library-agnostic Redis adapter (`NewRedis(RedisPubSub)`), `UnwrapForeign` self-echo filtering, and non-blocking `PublishQueue` / `PublishQueueReporting` / `PublishQueueAcked` (the last also reports a payload the backend took, so a caller can wait on its own message).
- **Use:** Mostly indirect (`framework.WithFanout` wires the event bus, island manager, and `SSEBroker`). Start at `core/fanout/fanout.go` (`Fanout`).

## API surface

### `core/mcp`
- **What:** Model Context Protocol JSON-RPC 2.0 server (tools, resources, templates, prompts, gates, stdio + HTTP/SSE transports, MCP Apps).
- **Use:** Direct via `app.MCP` or standalone. See dedicated guide: [mcp.md](mcp.md). Start at `core/mcp/server.go` (`Server`).

### `core/a2a`
- **What:** Agent2Agent v1.0 task-exchange JSON-RPC server (named Go skills, SSE streaming that re-checks owner, tenant and scopes on every event, Fetch Metadata and Origin checks, SSRF-guarded push webhooks that drop cookies and hide internal targets, owner-scoped memory/SQL stores).
- **Use:** Direct (`NewServer`). See [a2a.md](a2a.md). Start at `core/a2a/server.go` (`NewServer`).

### `core/openapi`
- **What:** OpenAPI 3.1 builder (`Spec`, `Build`, `SetDescription`, `Nullable`) plus `Handler` (auth-gated, per-request `RequestView` filtering that answers an empty document when the view is `nil`), `GatedHandler` (404 with `Cache-Control: no-store` on a refusal), `PublicHandler`, and script-free HTML `DocsHandler` / `DocsHandlerWith`.
- **Use:** Mostly indirect (generated from entities/routes via `App.OpenAPISpec`). Start at `core/openapi/spec.go` (`Spec`).

### `core/query`
- **What:** Parameterized SQL builders (`Select`/`QueryBuilder`, `Insert`/`InsertBuilder`, `Update`/`UpdateBuilder`, `Delete`/`DeleteBuilder`, `Count`/`CountBuilder`), transaction helper (`Transaction`), dialect detection (`IsPostgres`, `ProbePostgres`, `ProbePostgresStrict`), and identifier validation/quoting (`SafeIdent`, `IsSafeSingleIdent`, `SafeQuote`, `QuoteIdent`, `SafeColumns`, `SafeTableName`). `SQLiteNonCanonicalTimePredicate(layout, cols...)` returns a SQLite `WHERE` condition for the rows whose stored time text `SQLiteTimeFixes` would rewrite or refuse. `layout` is what `ProbeSQLiteBindLayout` returns; any layout but the space-separated one is checked as RFC 3339. Pass trusted, already quoted column names: they go into the SQL as they are. With no columns the condition is `0`, which matches no row.
- **Use:** Direct for custom SQL queries and repositories; `framework/crud` and `framework/migrate` build on it. Start at `core/query/query.go` (`QueryBuilder`).

### `core/migrate`
- **What:** Versioned SQL migration runner (`New`, `Register`, `RegisterFromReader`, `Up`, `Down`, `Status`, `Force`, `EnsureDatabase`) with SHA-256 checksums, dialect support (`DialectSQLite`, `DialectPostgres`), migration groups, and cross-replica locks.
- **Use:** Direct in standalone `core/` apps or via `framework.WithMigrations` in framework apps. See [migrations.md](migrations.md). Start at `core/migrate/migrate.go` (`Migrator`).

### `core/schema`
- **What:** Entity field definitions, value validation (including precise `json.Number`), and JSON Schema / OpenAPI property generation (`WireName`, character bounds, patterns, enums).
- **Use:** Direct in entity declarations. Start at `core/schema/schema.go` (`Field`, `Validate`, `JSONSchema`). `FieldProperty` is the one field-to-property mapping that `JSONSchema` and `openapi.FieldToSchema` both start from; they differ only in a relation's and a file's `format`, a UUID's `pattern` (JSONSchema) and `readOnly` (OpenAPI).

### `core/jcs`
- **What:** Stdlib-only RFC 8785 JSON Canonicalization Scheme (`CanonicalizeJSON` for raw untrusted bytes with strict checks, `Canonicalize` for Go values).
- **Use:** Indirect (signs A2A agent cards); direct when hashing/signing JSON. Start at `core/jcs/jcs.go` (`CanonicalizeJSON`).

## Content & rendering

### `core/render`
- **What:** Auto-escaping HTML engine (`HTML`, `Tag`, `Text`, `Raw`, `HTMLHandler` for `http.HandlerFunc` pages, `Attr` with an allow-list that drops `on*` event attributes, `SafeAttrName` exposing that allow-list, `Component[T]`, `Layout`) plus single-buffer top-down streaming (`Buf`, `Node`, `El`, `VoidEl`, `TextNode`, `IntNode`, `Group`, `Func`, `Render`) where `HTML` implements `Node`.
- **Use:** Direct for all SSR markup. Start at `core/render/html.go` (`HTML`, `HTMLHandler`) or `core/render/node.go` (`Node` / `Buf` for single-buffer streaming).

### `core/markdown`
- **What:** CommonMark-subset renderer with no third-party Markdown library, emitting `render.HTML` with all raw HTML escaped, safe URL filtering (`core-ui/urlsafe`), frontmatter stripping, table `\|` escapes, list items that may start with any block (``- ```go``), link and image titles (`[a](https://x.y "title")`) as an escaped `title` attribute, and `ParseFenceInfo` (`Lang` + `Meta` on `data-meta`, consumed by `ui.Markdown` / `CodeBlock`).
- **Use:** Direct. Start at `core/markdown/markdown.go` (`Render`). `Document.DepthExceeded` reports when the renderer fell back to inline text because blocks nested too deeply.

### `core/content`
- **What:** The saved form of an article: a versioned `Document` of blocks and marked text that belongs to no editor, its HTML (`Document.HTML`), `Document.Text`, `Excerpt` and `Headings`, and a `Format` for each way in and out: `HTML`, `Markdown`, `JSON`, `core/content/prosemirror` (ProseMirror and Tiptap) and `core/content/lexical`. A converter refuses what it has no place for (`ErrUnsupported`) instead of dropping it.
- **Use:** Mostly through `framework/contentui`, which adds your own blocks and the entity field; see [Rich content](content.md). Direct for an import or export script. Start at `core/content/document.go` (`Document`) or `core/content/format.go` (`Format`).

### `core/static`
- **What:** Hardened `fs.FS` / `embed.FS` file server (`Handler`, `Mount`): content-hash ETags (background-hashed over 16 MiB), `Range`/`206` support on seekable files, `Cache-Control`, `SPA` fallback (returns `404` for missing asset extensions instead of HTML), `NotFoundFile`, symlink escape refusal on `os.DirFS`, and cross-OS traversal/dotfile/Windows 8.3/backslash and multi-line ETag precondition checks (`Refuses`, `RefusesIn`, `IfNoneMatch`, `PreconditionStatus`, `NormalizeETagPreconditions`).
- **Use:** Direct for static assets. Start at `core/static/static.go` (`Handler`). An `If-Match` or `If-None-Match` made entirely of blank field lines (empty or only spaces and tabs) is treated as absent, so `If-Unmodified-Since` or `If-Modified-Since`, respectively, can still apply.

## App plumbing

### `core/config`
- **What:** Typed struct config loader (`config.Load(&cfg)`) reading `config:`, `default:`, `required:`, `sensitive:`, and `validate:` (`min`, `max`, `oneof`) tags from `EnvSource` or `MapSource`.
- **Use:** Direct at startup. Start at `core/config/config.go` (`Load`).
- **Key contracts:** Named nested structs get `SCREAMING_SNAKE_` prefixes; embedded structs promote keys without a prefix (like `encoding/json`); `encoding.TextUnmarshaler` fields bind via `UnmarshalText`; `sensitive` values are redacted from all error strings; integer overflow fails `Load`.
- **Bounds validation:** Repeated `min` or `max` rules use the highest minimum and lowest maximum, regardless of tag order. Both endpoints are included. If the highest minimum exceeds the lowest maximum, `Load` reports the field and both bounds before reading any source, even for fields in unset optional nested structs. String bounds count Unicode code points, not bytes.

### `core/dotenv`
- **What:** Layered `.env` loader (`Load`, `Parse`, `ReadFile`) that reads `.env`, `.env.<APP_ENV>`, and `.env.local` without overwriting environment variables already set in the process.
- **Use:** Direct at startup in `core/` apps (scaffolded in `--template=barebones`); `framework.NewApp` loads `framework.DefaultDotEnvPaths()` automatically at boot. See [dotenv.md](dotenv.md). Start at `core/dotenv/dotenv.go` (`Load`).

### `core/netguard`
- **What:** Shared SSRF & origin checks: `IsInternal` (loopback, private, link-local, CGNAT, metadata, IPv4-mapped/NAT64/SIIT/6to4/Teredo), `IsInternalName` (internal names in any spelling, a trailing dot or a Unicode look-alike included), `ParseHostIP` (every IPv4 and IPv6 spelling of a host, zone ids and legacy decimal, octal and hex literals included), `CheckHostLiteral` (refuses internal names, ambiguous leading-zero IPv4 hosts, and internal IP literals before DNS, skipping lookup only for canonical public IP literals), `GuardedTransport` (ignores `HTTP_PROXY`/`HTTPS_PROXY` so dial-time checks aren't bypassed), `GuardPlainTransport`, `GuardRoundTripper`, `CheckOutboundURL`, `OriginAllowed` (absent `Origin`, or one non-empty `Origin` line that is an `http`/`https` origin with no userinfo, path, `?`, or `#`, or an allow-list match), `IsLoopbackAuthority`, and for a local-only server `LoopbackGuards` (the Host authorities and Origins of the address it bound) with `HostAllowed` and `IsWildcardHost`. Every refusal of an internal name or address, from `CheckOutboundURL`, `ResolveGuard` or a guarded dial, matches `ErrInternalTarget` through `errors.Is`; its message names the address, so show an end user a fixed text instead.
- **Use:** Indirect (used by webhooks, A2A, harness, Web Bot Auth, MCP). Start at `core/netguard/netguard.go` (`IsInternal`).

### `core/textsafe`
- **What:** Text safety primitives: invisible/bidi/C0/C1/tag-character checks (`IsInvisible`, `IsUnsafe`, `StripInvisible`, `StripUnsafe`, preserving valid flag tag sequences), terminal sanitization (`ScrubTerminal`, and `StripANSI`, which removes whole escape sequences with their parameters), Postgres-safe text (`Storable` reports valid UTF-8 without NUL; `StorableText` rewrites any string into it, scrubbed), and panic logging (`Recovered`, `PanicOrigin`, `LogRecovered`, `LogPanic`—call directly as `defer textsafe.LogPanic(ctx, msg)`). `Recovered` renders an error or `fmt.Stringer` with its own method and any other value with `fmt`, but first walks the value's fields 8 levels deep, and each error it unwraps to, through `Unwrap() error` or `Unwrap() []error`, as a layer of its own. A value that holds a cycle, nests deeper than that, has an `Unwrap` chain longer than 64 errors, or reaches more than 65,536 pointers, maps, slices, structs and unwrapped errors renders as its Go type, such as `<*mypkg.Err>`. A method that calls itself forever with no cycle in its data still overflows the stack, as it does under `fmt`.
- **Use:** Mostly indirect; call `Storable` before raw SQL binds and `ScrubTerminal` before printing untrusted output. Start at `core/textsafe/textsafe.go`.

### `core-ui/urlsafe`
- **What:** The one allow-list for addresses that come from outside. `OK(u, policy)` reports whether `u` may go into a URL attribute under `Anchor`, `Resource` or `ImageSource`. `Media(ref)` reports whether an image or file column may hold `ref`: what `Resource` admits, unless it contains `..`.
- **Use:** Direct in code that writes an address into markup or a media column. The UI components, auto-CRUD and `gofastr validate` call it already. Start at `core-ui/urlsafe/urlsafe.go` (`go doc github.com/DonaldMurillo/gofastr/core-ui/urlsafe`).

### `core/webbotauth`
- **What:** RFC 9421 + Ed25519 inbound Web Bot Auth verification and SSRF-guarded key-directory fetching (`Provisional` under `core/`, with inbound verification marked experimental in [web-bot-auth.md](web-bot-auth.md)).
- **Use:** Indirect via `framework.WithWebBotAuth` / `framework.VerifiedAgent` (see [web-bot-auth.md](web-bot-auth.md)). Start at `core/webbotauth/webbotauth.go` (`Verifier`).

### `core/backoff`
- **What:** Shared retry-delay policies (`Exponential`, `At`, `Jitter`) used by the outbox, queue, webhook, and log batteries.
- **Use:** Indirect or direct when building custom retry loops. Start at `core/backoff/backoff.go` (`Exponential`).

### `core/tracing`
- **What:** OpenTelemetry client spans for SQL (`OpenDB`, `WrapConnector`), outbound HTTP (`Transport`, `PropagateTraceContext`), and background jobs (`Job`), recording on the global `TracerProvider`.
- **Use:** Direct when instrumenting custom DB connections, HTTP clients, or background workers. See [observability.md](observability.md). Start at `core/tracing/tracing.go`.

### `core/moduleproto`
- **What:** Newline-delimited JSON-RPC 2.0 wire protocol (`Codec`, `Peer`, `Frame`, `Negotiate`, `WaitForReady`) between the GoFastr host and out-of-process third-party modules.
- **Use:** Direct when writing a Go process module; see [process-modules.md](process-modules.md). Start at `core/moduleproto/doc.go`.

### `core/unmounted`
- **What:** Runtime registry (`Register`, `List`, `Copy`) recording which GoFastr packages are compiled into the binary as unmounted local copies (`App.Unmounted` reads this runtime registry; `gofastr audit deps` separately reads `gofastr.settings.yml`, which can list unmounted copies not compiled into the binary).
- **Use:** Indirect via `gofastr unmount`; see [unmount.md](unmount.md). Start at `core/unmounted/unmounted.go`.

### `core/yaml`
- **What:** Dependency-free YAML parser (`Parse`, `Node`, `ExpectMap`, `BoolValue`, `FormatKey`) used by `gofastr` for `gofastr.yml`, `gofastr.settings.yml`, and upgrade manifests.
- **Use:** Indirect or direct when parsing GoFastr-subset YAML without external dependencies. Start at `core/yaml/yaml.go` (`Parse`).

### `core/fuzzy`
- **What:** Dependency-free `Levenshtein` edit distance for "did you mean …" suggestions.
- **Use:** Indirect. Start at `core/fuzzy/fuzzy.go` (`Levenshtein`).

### `core/bom`
- **What:** Drops a single leading UTF-8 byte order mark (`UTF8`) from hand-written text files (`Trim`, `TrimBytes`) before parsing.
- **Use:** Direct when parsing developer-edited text files (used by `core/dotenv`, `core/markdown`, `core/yaml`, `core/migrate`, and `core-ui/ownstyle`). Start at `core/bom/bom.go` (`go doc github.com/DonaldMurillo/gofastr/core/bom`).

### `core/mountpath`
- **What:** Path-only prefix canonicalization (`NormalizePrefix`) and literal battery mount-path validation (`Validate`, `ValidateSegments`) enforcing clean absolute paths clear of reserved `/__gofastr` routes.
- **Use:** Direct or indirect (shared by `framework.App`, `framework/routegroup`, `battery/auth`, `battery/relay`, `battery/rtc`, and generators). Start at `core/mountpath/mountpath.go` (`go doc github.com/DonaldMurillo/gofastr/core/mountpath`).

### `core/settle`
- **What:** Bounded, cancellation-detached context (`Timeout`, `Context`) for post-work outcome writes (acks, nacks, delivery records, bulk job settlement) so shutdown does not drop an outcome write or hang indefinitely.
- **Use:** Direct for post-handler outcome writes (used by `framework/entityui`, `battery/queue`, and `battery/webhook`; paired with the `settlectx` analyzer). Start at `core/settle/settle.go` (`go doc github.com/DonaldMurillo/gofastr/core/settle`).

### `core/lazyre`
- **What:** A package-level regular expression (`Pattern`) that compiles on its first use instead of at startup, plus `Compile` for reusing dynamic patterns (such as schema `Field.Pattern` checks) via a bounded cache. An invalid `Pattern.Expr` panics on first use, so match each pattern in a test.
- **Use:** Direct in place of a package-level `regexp.MustCompile` or repeated `regexp.Compile` (shared by `battery/auth`, `battery/consent`, `core/schema`, `framework`, and `core-ui`). Start at `core/lazyre/lazyre.go` (`go doc github.com/DonaldMurillo/gofastr/core/lazyre`).

### `core/hostenv`
- **What:** Reads the `GOFASTR_` variables that the framework and a battery both act on: `Secret` (`GOFASTR_SECRET`), `Setup` (`GOFASTR_SETUP`, as `SetupAuto`, `SetupOff` or `SetupForce`) and `InBrowser` (`GOFASTR_WASM_HOST`).
- **Use:** Indirect (used by `framework`, `battery/auth`, `battery/localfirst`, and `battery/setup`). Start at `core/hostenv/hostenv.go` (`go doc github.com/DonaldMurillo/gofastr/core/hostenv`).

## Common mistakes

- **Conflating `render.HTML` and `handler.HTML`.** `render.HTML` is the safe HTML fragment value type; `handler.HTML` is a `ResponseType` that writes `text/html` through `Respond`.
- **Treating `core/fanout` as durable.** It is lossy and best-effort—disconnected subscribers miss messages. Use `battery/queue` or the outbox for guaranteed delivery.
- **Expecting `core/markdown` to pass through raw HTML.** It escapes all HTML by design (only standalone `<!-- ... -->` comment blocks are omitted); build custom HTML with `core/render`.
- **Adding `on*` handlers via `render.Attr`.** The allow-list drops them—use `data-cui-*` attributes via `core-ui/interactive` instead.
