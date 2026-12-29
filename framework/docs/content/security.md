# Security defaults

`core/middleware` provides the defensive HTTP stack that `framework.NewApp` wires by default. Keep the defaults and tune individual knobs rather than rebuilding the chain from scratch.

## The default stack

`framework.NewApp` installs this middleware chain on `app.Router()` unless you pass `WithoutDefaultMiddleware()`. Calling `app.Use(...)` appends to this chain—it does not replace or disable the defaults.

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core/middleware"
import "time"
-->
```go
middleware.Recovery()
middleware.RequestID()
middleware.Compress()          // only when AppConfig.Compression is true
middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})
middleware.Timeout(30 * time.Second)
```

When enabled, `WithI18n` sits between `RequestID` and `SecurityHeaders`, and `WithIdempotency` mounts innermost via `router.UseInner` (after your auth and tenant middleware). A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) refuses its default in-memory store on more than 1 replica, where a retry that reaches another replica runs twice, and warns on a host that scales to zero (see [Idempotency](idempotency.md)).

- **`Recovery`** catches panics and responds with `500` (`Cache-Control: no-store`, stripping handler representation headers like `ETag` or `Content-Type` so a panicking asset handler is never cached as the asset). If a panic occurs after headers/bytes were already sent, it logs the stack and closes the connection so error text is never appended to a `200` body. The logged value goes through `textsafe.Recovered`, so a value `fmt` cannot print, such as a map that holds itself, is logged as its Go type instead of crashing the process.
- **`RequestID`** generates or echoes `X-Request-ID` so downstream logs share a trace ID.
- **`Timeout`** enforces a 30s request deadline (override app-wide with `AppConfig.RequestTimeout` or per route with `SetRouteTimeout`). A buffered timeout returns `504` with `Cache-Control: no-store` and drops stale representation headers.
- **Listener-wide gates:** Router middleware only covers router-handled paths. To guard every request on the listener (including setup wizards or worker muxes), call `app.WrapServer(func(http.Handler) http.Handler)` before `Start`.
- **Access logging:** Deliberately omitted from the default chain so `battery/log` doesn't double-log; for basic request logs without `battery/log`, add `middleware.LoggingFn(app.Logger)`.

### Compression

Compression is off by default because most deployments terminate it at a CDN or reverse proxy. Enable it when the app serves clients directly:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
-->
```go
app := framework.NewApp(framework.WithConfig(framework.AppConfig{
    Compression: true,
}))
_ = app
```

`Compress` gzips HTML, CSS, JS, JSON, XML, SVG, and plain text responses ≥1 KB when `Accept-Encoding` allows gzip, and adds `Vary: Accept-Encoding`. It skips `HEAD`, `Range`, `text/event-stream`, pre-encoded bodies, `204`/`206`/`304`, and hijacked connections. Strong `ETag` values gain a `-gzip` suffix and still revalidate cleanly (`If-None-Match` and `If-Match`, skipping empty and space-or-tab-only field lines when rewriting gzip tags). A `304` carries the `-gzip` tag only when the tag it matched was a gzip tag the client sent. Responses marked `immutable` (hashed static assets, `runtime.js`, `manifest.js`) are compressed at best level and cached by content hash after their second request.

**BREACH note:** Compressing a page that reflects attacker input next to a secret leaks the secret via response size. GoFastr masks CSRF tokens automatically (see [Masked tokens](#masked-tokens)); avoid rendering raw app secrets (API keys, invite tokens) beside reflected input.

## SecurityHeaders

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core/middleware"
-->
```go
middleware.SecurityHeaders(middleware.SecurityHeadersConfig{
    ContentSecurityPolicy: "default-src 'self'; img-src 'self' https://cdn.example.com",
    ReferrerPolicy:        "strict-origin-when-cross-origin",
    FrameOptions:          "SAMEORIGIN",
    PermissionsPolicy:     "geolocation=(self)",
})
```

| Header | Default |
|---|---|
| `Content-Security-Policy` | `default-src 'self'; img-src 'self' data:; object-src 'none'; worker-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; require-trusted-types-for 'script'; trusted-types gofastr` |
| `X-Content-Type-Options` | `nosniff` (always on, not configurable) |
| `Referrer-Policy` | `no-referrer` |
| `X-Frame-Options` | `DENY` |
| `Permissions-Policy` | `geolocation=(), microphone=(), camera=()` |
| `Cross-Origin-Opener-Policy` | `same-origin` (can isolate OAuth popups; override if your flow uses `window.opener`) |
| `Cross-Origin-Resource-Policy` | `same-origin` (blocks cross-origin `<img>`/asset embeds; set `cross-origin` on public asset routes if needed) |
| `Strict-Transport-Security` | `max-age=31536000` (1 year), **HTTPS responses only** |

If you supply a custom `ContentSecurityPolicy`, it replaces the default whole. Keep `object-src 'none'`, `form-action 'self'`, `worker-src 'self'`, `base-uri 'none'` and the Trusted Types directives (`middleware.TrustedTypesDirectives()` returns them)—`default-src` does not cover `form-action` or `object-src`.

**HSTS** is emitted automatically on direct TLS and on proxy-terminated HTTPS (`X-Forwarded-Proto: https`) **when the peer is listed in `AppConfig.TrustedProxies` or `SecurityHeadersConfig.TrustedProxies`** (never from untrusted peers or plain-HTTP local dev). Set `Secure: true` to emit HSTS unconditionally behind an unlisted proxy, `HSTSMaxAge: -1` to disable, or set `HSTSIncludeSub` / `HSTSPreload`.

**Behind a TLS-terminating proxy you have not listed**, nothing fails: HSTS is left off, CSRF falls back from `__Host-csrf` (Secure) to `csrf_token` without `Secure`, the uihost session cookie on a loopback host falls back from `__Host-gofastr-session` to `gofastr-session`, the setup wizard cookie loses `Secure`, and absolute URLs say `http://`. So the first request that carries `X-Forwarded-Proto: https` from a peer outside the trusted list logs one `slog` warning per process. It names the peer and says to list it in `AppConfig.TrustedProxies` or `uihost.WithTrustedProxies` if that peer is your reverse proxy. A client that sends the header itself also triggers the warning, so check the address before you list it. The App puts its list on every request it serves, `WrapServer` wrappers and the setup wizard included, so `handler.IsHTTPS(r)` and `ratelimit.ClientIP(r)` give the same answer everywhere.

To make the same call in your own handler (to mark a cookie `Secure`, say), use `handler.IsHTTPS(r)` from `core/handler`: true over TLS, or when a proxy in `AppConfig.TrustedProxies` sent `X-Forwarded-Proto: https`.

Every `TrustedProxies` setting (`AppConfig`, `uihost.WithTrustedProxies`, `island.WithTrustedProxies`, `SecurityHeadersConfig`, `CSRFConfig`, `RateLimitConfig`, `ratelimit.Config`) panics when it is built if an entry is neither an IP address nor a CIDR, naming the setting and the entry. Blank entries are skipped.

**First-paint inline hashes:** To paint on the first response, `uihost` inlines small (≤16 KiB compressed) head resources (color-scheme bootstrap, matched component CSS, `app.css`) and appends their `'sha256-...'` hashes to the response CSP header. If a reverse proxy or CDN overwrites CSP outside Go, pass `uihost.WithNoInlineFirstPaint()` so all head assets stay external links. Avoid adding `'strict-dynamic'` unless you also allow third-party script hosts—`'strict-dynamic'` causes CSP3 browsers to ignore `'self'`, blocking `/__gofastr/runtime.js` unless you hash or nonce every script tag.

### Trusted Types

The default policy ends with `require-trusted-types-for 'script'; trusted-types gofastr`. In browsers that support Trusted Types, a plain string can no longer reach an HTML or script sink (`innerHTML`, `outerHTML`, `insertAdjacentHTML`, `DOMParser.parseFromString`, `document.write`, `eval`, a created `<script>`'s or a `Worker`'s URL): only a value made by an allowed policy passes, and only the policy named `gofastr` may be created. The runtime creates that policy (`middleware.TrustedTypesPolicy`) and routes every HTML string and script URL it writes through it; `core-ui/check`'s `LintTrustedTypesSinks` keeps the framework's own JavaScript on it. The lint flags `eval`, `window.eval` and `globalThis.eval`. The policy checks nothing: `window.__gofastr.updateHTML`, `fetchPage` and the internal `_html` / `_scriptURL` wrappers write their caller's string, so pass them only trusted HTML.

Link previews: Apple's preview in iMessage loads the page in WebKit and creates Trusted Types policies of its own, so under the named list it shows no card. A request whose User-Agent names `facebookexternalhit/` or `Twitterbot/` (Apple's fetch sends both) gets `trusted-types * 'allow-duplicates'` instead: sinks still need a policy, but any name may create one. That response adds `Vary: User-Agent`, so a cache never serves it to a browser. Faking the User-Agent loosens only the faker's own copy of the page. A static export's policy can't vary per request, so exported pages still show no iMessage card.

Your own scripts follow the same rule: build elements with `createElement` and `textContent`, or create a policy and name it:

<!-- gofastr:compile
stmt: _ = app
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/core/middleware"
-->
```go
app := framework.NewApp(framework.WithSecurityHeaders(middleware.SecurityHeadersConfig{
    TrustedTypesPolicies: []string{"charts"}, // trustedTypes.createPolicy('charts', {...}) in your script
}))
```

Listing `default` only allows that name; your script still creates it with `trustedTypes.createPolicy("default", {...})`, and its callbacks decide what passes (one that returns every string unchanged lets injected strings through). `NoTrustedTypes: true` drops both directives. Both settings shape only the built-in policy; a `ContentSecurityPolicy` you set is sent as written.

A script gated on cookie consent needs no policy of its own: [`battery/consent`](consent.md) serves each `consent.Script` same-origin and puts its `<script src>` only on the pages of a visitor who granted its category.

### Media sources

The default policy has no `media-src`, so `<audio>` and `<video>` fall back to `default-src 'self'` and load only from your own origin. To play files from another host, list it in `MediaSources`:

<!-- gofastr:compile
stmt: _ = app
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/core/middleware"
-->
```go
app := framework.NewApp(framework.WithSecurityHeaders(middleware.SecurityHeadersConfig{
    MediaSources: []string{"https://media.example.com/tracks/"},
}))
```

The default policy then carries `media-src 'self' https://media.example.com/tracks/`, each source once (`middleware.MediaSrcDirective` builds it). A source with a path only matches files under it. A source that is blank or holds a space, quote, comma, semicolon, backslash or control byte panics when the middleware is built, and so does setting `MediaSources` beside `ContentSecurityPolicy`, because your own policy replaces the default one: write `media-src` into that policy instead.

### Connect sources

The default policy has no `connect-src`, so `fetch`, `XMLHttpRequest`, `EventSource`, and WebSockets fall back to `default-src 'self'`. To allow browser connections to external APIs without replacing the entire `ContentSecurityPolicy`, list those origins in `ConnectSources`:

<!-- gofastr:compile
stmt: _ = app
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/core/middleware"
-->
```go
app := framework.NewApp(framework.WithSecurityHeaders(middleware.SecurityHeadersConfig{
    ConnectSources: []string{"https://api.github.com"},
}))
```

The default policy then carries `connect-src 'self' https://api.github.com`, each source once (`middleware.ConnectSrcDirective` builds it). It applies the same bare-source validation and panics if set beside `ContentSecurityPolicy`.

### Violation reports

`framework.WithCSPReports(fn)` mounts `handler.CSPReportHandler` at `POST /__gofastr/csp-report` (`middleware.CSPReportPath`) and points the default chain's policy at it: a `Reporting-Endpoints: csp-endpoint="…"` header (beside any endpoints already set), `report-to csp-endpoint` and `report-uri`, and `'report-sample'` in the built-in policy. An existing `csp-endpoint` on any `Reporting-Endpoints` line takes precedence. The middleware keeps existing endpoints and drops blank header lines. A nil `fn` logs at most 20 reports a minute at warn level.

<!-- gofastr:compile
stmt: _ = app
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/core/handler"
import "net/http"
import "log/slog"
-->
```go
app := framework.NewApp(framework.WithCSPReports(func(r *http.Request, rep handler.CSPReport) {
    slog.WarnContext(r.Context(), "csp", "directive", rep.EffectiveDirective, "blocked", rep.BlockedURL)
}))
```

The sink reads both formats (`application/reports+json`, `application/csp-report`), takes at most 64 KiB and 16 reports per request, decodes with `handler.UnmarshalStrict` (a repeated or case-folded key is a 400), escapes and caps every field at 256 bytes, and cuts URLs at their query. Anyone can post to it, so treat a report as a hint. `middleware.CSRF` lets a `POST` with a report content type through without a token, since a cross-site page cannot send either type without a preflight. To report elsewhere, set `SecurityHeadersConfig.CSPReportURI`; a policy of your own that already names `report-to` or `report-uri` is sent as written.

### Configuring the default chain's headers

Override individual headers on `NewApp` without duplicating the middleware:

<!-- gofastr:compile
stmt: _ = app
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/core/middleware"
-->
```go
app := framework.NewApp(framework.WithSecurityHeaders(middleware.SecurityHeadersConfig{
    ContentSecurityPolicy: "default-src 'self'; style-src 'unsafe-inline'; img-src 'self' data:",
}))
```

Unset fields keep their strict defaults.

### Static exports

A static export (the app binary's `--export <dir>` flag) embeds the CSP into each page via `<meta http-equiv="Content-Security-Policy">` and writes a `_headers` file for hosts like Netlify or Cloudflare Pages. It carries the same Trusted Types directives, shaped by the app's `TrustedTypesPolicies` and `NoTrustedTypes`, and the same `media-src` and `connect-src` from its `MediaSources` and `ConnectSources`. The export fails if `MediaSources` or `ConnectSources` is set beside `ContentSecurityPolicy`.

**The `<meta>` tag cannot enforce clickjacking protection.** Per CSP Level 3, browsers ignore `frame-ancestors` inside `<meta>` policies (and static exports emit no `X-Frame-Options` header). Hosts that ignore `_headers` (S3, GitHub Pages) serve exported pages with no clickjacking guard unless you configure your CDN to send `Content-Security-Policy` (or `X-Frame-Options: DENY`) as a real HTTP response header.

## CORS

CORS is **not** in the default chain. Mount it globally (`app.Use`) or on a route group (`Group("/api", middleware.CORS(cfg))`) when browser clients call your API from another origin:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core/middleware"
import "net/http"
-->
```go
middleware.CORS(middleware.CORSConfig{
    AllowedOrigins: []string{"https://app.example.com"},
    AllowedMethods: []string{http.MethodGet, http.MethodPost},
    AllowedHeaders: []string{"Authorization", "Content-Type"},
})
```

Preflights (`OPTIONS` with both `Origin` and `Access-Control-Request-Method`) return `204` for allowed origins and `403` for rejected ones; non-preflight `OPTIONS` requests reach your router. Set `AllowAnyHeader: true` or `AllowAnyMethod: true` to reflect requested header/method names (capped at 64 well-formed names, with the appropriate `Vary` header).

## CSRF

```go
middleware.CSRF(middleware.CSRFConfig{
    CookieName:   "fui_csrf",
    HeaderName:   "X-CSRF-Token",
    Skip:         middleware.SkipBearerAuth(),
    SecretKey:    loadCSRFKeyFromEnv(), // 32+ random bytes
    CookieSecure: true,                 // production HTTPS
})
```

- Sets a signed cookie on safe requests and requires a matching header (`X-CSRF-Token`) or form field on mutating requests (`POST`, `PUT`, `PATCH`, `DELETE`).
- `SkipBearerAuth()` skips CSRF for `Authorization: Bearer ...` and `X-API-Key` (never for Basic/Negotiate, which browsers auto-attach).
- **Always set `SecretKey` in production.** Rotate keys without breaking in-flight forms by listing retiring keys in `AdditionalKeys`. Safe-method requests automatically self-heal stale or invalid CSRF cookies.
- Over HTTPS (direct TLS, `CookieSecure: true`, or `X-Forwarded-Proto: https` from a peer listed in `AppConfig.TrustedProxies` or `CSRFConfig.TrustedProxies`), cookies get the `__Host-` prefix and `Secure` flag (blocking sibling-subdomain cookie tossing) unless `NoHostPrefix: true`.

### Masked tokens

Render `middleware.MaskCSRFToken(token)` into HTML—never the raw cookie value (`middleware.TokenFromContext` returns the raw token). Masking XORs the token with a fresh per-render pad (`m1....`) to prevent BREACH attacks; the middleware unmasks automatically on submit. `ui.Form` and `battery/auth`'s `CSRFToken` / `CSRFTokenFromCtx` already return masked tokens. `middleware.CSRFHiddenInput(masked)` returns the hidden `_csrf` input (`middleware.CSRFFormField`) for a masked token, or `""` for an empty one; `ui.Form` and `battery/auth`'s `CSRFInputHTML` / `CSRFInputFromCtx` render it.

Entity MCP write tools and A2A skills re-dispatch writes through your router with the caller's cookies and forward `middleware.VerifiedCSRFSubmission(ctx)` so nothing bypasses CSRF.

## Cross-site form guard (Fetch Metadata)

CRUD and declared entity endpoints refuse forged cross-site writes automatically, but routes you mount directly with `app.Router().HandleFunc` get **no** automatic CSRF check. Wrap hand-mounted mutating routes with `handler.RefuseCrossSite` (or mount `middleware.CSRF`):

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core/handler"
import "net/http"
var saveProfile http.HandlerFunc
var mux = http.NewServeMux()
-->
```go
mux.Handle("POST /profile", handler.RefuseCrossSite(saveProfile))
```

It returns `403` for non-GET/HEAD/OPTIONS requests with a content type another site can post without a preflight (`handler.IsForgeableRequest`: a form's, none, or the browser's own hyperlink-audit ping and CSP report) coming from another site (`handler.IsCrossSiteRequest`: checks `Sec-Fetch-Site` with an `Origin`-vs-`Host` fallback, including sibling-subdomain checks). Every `Sec-Fetch-Site` header line and comma-separated token is read, in any case, and the strictest value decides. `handler.IsCrossOriginFetchMetadata` answers for `Sec-Fetch-Site` alone (`cross-site` or `same-site`, no `Origin` comparison) where a transport holds such a request to an allow list. For `fetch()`-only endpoints where `Origin: null` (sandboxed iframes) should also be refused, use `handler.IsCrossSiteRequestStrict`. Leave routes that legitimately receive cross-site POSTs (such as Apple's OAuth `form_post` callback) unwrapped.

**Same-site hop pages:** Because session cookies are `SameSite=Strict`, top-level links arriving from another site (email, chat) omit the cookie. Handlers that need the cookie on arrival (OAuth callbacks, email verification, guarded pages under `auth.SessionMiddleware`) return a tiny same-origin hop page (`Refresh: 0;url=...` + Continue link) using `handler.NeedsSameSiteHop` / `handler.SameSiteHopTarget` so the browser reloads same-site with the cookie attached. See [auth.md](auth.md#a-link-from-another-site-into-a-guarded-page).

For clients without `Sec-Fetch-Site`, `handler.SameSiteHopTarget` puts
`gofastr_hop=1` in the target's query, before any fragment, so the server
can recognize the reload.

### Consent cookie

`battery/consent` keeps a visitor's cookie choice in `__Host-gofastr-consent` (`gofastr-consent` over plain HTTP): `Path=/`, `HttpOnly`, `SameSite=Lax`, `Secure` over HTTPS. It is unsigned on purpose, since editing it changes only the editor's own consent. Its endpoint, `POST /__gofastr/consent`, is wrapped in `handler.RefuseCrossSite` and works under `middleware.CSRF`. Like the CSRF cookie, it is `Secure` behind a TLS proxy only when `AppConfig.TrustedProxies` lists the proxy. See [Cookie consent](consent.md).

### Resource isolation

Opt-in: `framework.WithResourceIsolation(allow)` refuses, with `403`, any request whose `Sec-Fetch-Site` names another origin (a same-site sibling included) unless it is a `GET`/`HEAD` navigation into a page or frame: a `<script>`, `<img>`, `fetch()`, form post or `<object>` from another site. Requests with no Fetch Metadata (curl, crawlers, older browsers) pass, the embed loader is always admitted, and every answer varies on the three `Sec-Fetch-*` headers so a shared cache cannot serve an allowed copy to a refused request. Admit CORS APIs, browser-called webhooks and OAuth `form_post` callbacks with `allow`:

<!-- gofastr:compile
stmt: _ = app
import "github.com/DonaldMurillo/gofastr/framework"
import "net/http"
import "strings"
-->
```go
app := framework.NewApp(framework.WithResourceIsolation(func(r *http.Request) bool {
    return strings.HasPrefix(r.URL.Path, "/api/public/") || r.URL.Path == "/auth/apple/callback"
}))
```

Outside the default chain, wrap a handler with `handler.IsolateResources(allow)`; `handler.IsCrossOriginSubresource` is the same test as a predicate.

## Secret rotation

Both `GOFASTR_SECRET` (uihost session tokens) and `AuthConfig.JWTSecret` (auth JWTs) rotate without mass logouts: sign with the new key, verify against new **or** previous keys for one TTL, then remove the old key. Every secret passed to `GOFASTR_SECRET` or `WithSecretRotation` must be at least 32 characters (`WithSecretRotation` panics on shorter values).

```go
// uihost sessions (or env: GOFASTR_SECRET + GOFASTR_SECRET_PREVIOUS)
app := framework.NewApp(framework.WithSecretRotation(newSecret, oldSecret))

// battery/auth JWTs
mgr := auth.New(auth.AuthConfig{
    JWTSecret:          newSecret,
    JWTPreviousSecrets: []string{oldSecret},
})
```

Production mode still requires a non-empty current `JWTSecret`.

## Rate limiting

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core/middleware"
import "time"
-->
```go
middleware.RateLimit(middleware.RateLimitConfig{
    Capacity:    100,         // peak burst
    RefillEvery: time.Minute, // +RefillBy tokens per interval
    RefillBy:    100,
    MaxKeys:     100_000,     // resident-bucket cap (default)
})
```

- Token-bucket per key, defaulting to `RemoteAddr`. `X-Forwarded-For` is ignored unless both `TrustProxyHeaders` and `TrustedProxies` are configured (parsed right-to-left to ignore client-spoofed left hops).
- Caps memory at `MaxKeys` (shedding nearly-full buckets first under IPv6 floods).
- Emits IETF `RateLimit-Limit`, `RateLimit-Remaining`, and `RateLimit-Reset` headers (disable with `OmitBudgetHeaders: true`), plus `Retry-After` on 429.
- For sliding-window lockouts (e.g., login throttling, where leaking remaining attempts helps brute-forcers) or multi-replica shared stores, use `framework/ratelimit` (see [rate-limit.md](rate-limit.md)).

## Cache policy for per-user responses

RFC 9111 restricts shared caching for `Authorization` headers, **not** cookie-authenticated responses. GoFastr therefore stamps `Cache-Control: no-store` (plus `Vary: Cookie` on pages) on authenticated CRUD responses, `uihost` pages and guarded recovery screens (`uihost.UIHost.RenderScreen`), auth listings, and A2A responses unless a handler explicitly sets its own `Cache-Control`.

The exception is a screen marked `app.Shared`. Its page is rendered with no user, session, cookie or CSRF token in reach, holds none of them, and goes to every visitor alike. With `uihost.WithPageCDN` it leaves with `Cache-Control: public, max-age=0, s-maxage=N`, and only when nothing has set a cookie on it. A screen with a policy cannot be shared. See [Shared pages](shared-pages.md#a-shared-page-is-public).

For guarded recovery screens:
- Never cache per-user failure screens in shared proxies.
- Return the same status/screen for expired and missing sessions so callers can't probe session existence.
- Keep status codes truthful (`401`/`403` for auth failures, `410`/`404` for missing resources, plain `404` for unmatched paths).

## Local control planes & DNS rebinding

Loopback-bound control surfaces verify `Host` (not just `Origin`) to block DNS rebinding attacks:

- **`/mcp`:** `core/mcp.Server` checks same-origin `Origin`; use `SetAllowedHosts` or `SetRequireLoopbackHost(true)` on local transports (`gofastr dev` pins loopback automatically). Allow tunnels via `SetAllowedOrigins`.
- **`gofastr harness`**, **`kiln serve`**, and **`battery/service`**: all pin `Host` when bound locally. The harness chat page, `gofastr dev`'s hold page, `gofastr theme edit` and the harness web sidecar pin it to the exact authorities of the address they bound, through `netguard.LoopbackGuards` and `netguard.HostAllowed`. `kiln` also refuses request-supplied agent commands unless started with `--allow-custom-agent`.

On a public bind (`--addr 0.0.0.0:...`), `kiln serve` skips the `Host` pin and prints a warning that its tool API is unauthenticated. `gofastr harness` refuses to start. `gofastr theme edit` serves on `127.0.0.1` when given a wildcard address (`0.0.0.0`, `::`) and refuses any other public one. `battery/service` logs a warning and still pins `Host`.

## Entity, CRUD & widget security

### Default CRUD authentication

Auto-CRUD is **secure by default**: any entity declaring none of `OwnerField`, `Access`, or `Public: true` requires an authenticated session (`core/handler.GetUser`) on every REST, MCP, and `/{table}/llm.md` route.

Opt-outs in precedence order:
1. **`Scope.OwnerField`:** Enforces per-user ownership on every read and write (anonymous requests get `401`, and in-process `TypedQuery` reads and bulk writes fail closed when `ctx` has no owner unless opted in with `owner.AllowCrossOwner(ctx)`). Set `Scope.CrossOwnerRead` to an RBAC permission to widen **reads only** for staff/admin roles (fail-closed; multi-tenant boundaries still hold).
2. **`Exposure.Access`:** RBAC controls each operation (`Read`, `Create`, `Update`, `Delete`). Once any field is set, a blank `Read` is public, while a blank write (`Create`/`Update`/`Delete`) is denied to everyone—including wildcards. Use `framework.Anyone` to deliberately open a write (e.g., a public contact form).
3. **`Exposure.Public: true`:** Opens every read and write to anonymous callers (`gofastr generate` prints a warning for every public entity).

Pair with `Exposure.ReadScope` to filter *which rows* a caller sees (e.g., anonymous visitors see `status=published`, signed-in or `Unrestricted` roles see drafts). `BeforeGet` read scopes also bind `PUT`/`PATCH`/`DELETE`/transitions/`_batch` so callers get `404` on rows they cannot read.

### Masked fields (`NoQuery`) & FK scope checks

Redacting a field in `AfterGet`/`AfterList` does not stop callers from extracting the stored value character-by-character via `?field_like=...` or `?sort=field`. Mark redacted columns `NoQuery` (`no_query: true`):
- Every HTTP/wire query surface (flat filters, `?sort=`, `?where=`, `?rel.field=`, scoped includes, DSL, `SearchFields`, cursors, and app-spec `stat_card`/`chart` fields) refuses it (`400` at runtime or panic at `Define`).
- In-process Go code (`TypedQuery.Where`) is intentionally **not** blocked on `NoQuery` columns so background jobs and read-modify-write paths can query the real value (owner and tenant scoping still fail closed when `ctx` lacks an owner or tenant unless `owner.AllowCrossOwner(ctx)` / `tenant.AllowCrossTenant(ctx)` is set); pass `crud.WithReadHooks(ctx)` whenever in-process reads return rows to end users (see [hooks-and-transactions.md](hooks-and-transactions.md)).
- `Hidden` removes a column from both responses and queries (indistinguishable from a non-existent column).
- **BelongsTo FK writes are scope-checked:** Creating or updating a BelongsTo foreign key referencing a row the caller cannot read under the target's owner/tenant/read scopes returns `404` (same as reading that row), unless exempted by `owner.AllowCrossOwner`, `CrossOwnerRead`, `tenant.AllowCrossTenant`, `crud.WithServerWrites`, or unchanged on update.

### Widget signal exposure

Widget `/state` endpoints are unauthenticated and process-global by default—only expose public display data unless gated. Set `Definition.RequireSession` (any valid browser session, anti-recon) or `Definition.RequireAuthenticated` (signed-in user). Both fail closed if no host predicate is installed, and SSR-inlined chrome obeys the same gate (`widget.GateSatisfied`).

### OpenAPI note for auth endpoints

`App.OpenAPISpec(title)` (`framework/openapi.EntityOpenAPIFor`) documents entity CRUD, bulk/export/pick routes, and declared custom endpoints using your app's `APIPrefix` and `JSONCase`. Plugin-registered `battery/auth` routes (`/auth/*`) are not yet included in the generated OpenAPI spec; if your gateway needs them in OpenAPI, merge a hand-written sibling spec.

### SQLite write availability

SQLite serializes writes; heavy concurrent write traffic can stall non-write requests. Set `MaxOpenConns(1)`, offload heavy writes to a background queue, or switch to Postgres (see [migrations.md](migrations.md)).

## Middleware inventory (`core/middleware`)

- `RequestID()` — generates/echoes `X-Request-ID`.
- `Recovery()` — panic → `500` (`no-store`) or connection close if response already started.
- `Logging()` / `LoggingFn(getLogger)` / `LoggingWithWriter(w)` / `SampledLogging(n, slow)` / `DiscardLogging()` — request logging.
- `SecurityHeaders(SecurityHeadersConfig)` — CSP, HSTS, frame, referrer, permissions headers.
- `TrustedTypesDirectives(names...)` — the built-in policy's Trusted Types directives, for a policy you write yourself.
- `CORS(CORSConfig)` — cross-origin headers and preflights.
- `CSRF(CSRFConfig)`, `MaskCSRFToken(token)`, `CSRFHiddenInput(masked)`, `VerifiedCSRFSubmission(ctx)` — double-submit CSRF protection. `CSRFConfig.Carries(r, token)` reports whether a request sends `token`, masked or not, in the config's `HeaderName` or `FormField`, and leaves the body readable; it does not check the cookie.
- `Compress()` — gzip compression for text responses.
- `RateLimit(RateLimitConfig)` — per-key token bucket.
- `Timeout(d)` — per-request context deadline.
- `NewMetrics()` / `MetricsMiddleware` / `MetricsHandler` — Prometheus RED metrics.
- `Tracing()` — OpenTelemetry request spans.

## Common mistakes

- **Relaxing CSP globally to fix one third-party asset.** Override only the needed directive (`script-src`, `style-src`) via `WithSecurityHeaders`; never replace `default-src 'self'` with `'unsafe-inline'`.
- **Disabling `Recovery` because handlers "don't panic".** One unhandled panic kills the request without writing a response, hanging the client.
- **Mounting CORS before `RequestID`.** Keep `RequestID` outermost so preflight logs still carry trace IDs.
- **Masking PII in `AfterGet`/`AfterList` without `NoQuery`.** Callers can still leak the real value via filter and sort queries.
