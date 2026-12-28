# Analytics recipes

GoFastr gives you two clean ways to add product and traffic analytics without breaking your strict `default-src 'self'` CSP or shipping heavy client bundles: first-party proxying for external analytics vendors, or lightweight server-side SQL rollups inside your own database.

## Recipe 1: First-party external analytics (`battery/relay`)

If you use Plausible, Umami, PostHog, or another hosted analytics tool, proxy its script and beacon endpoints through your own origin with [`battery/relay`](relay.md):

- Keeps `default-src 'self'` intact (no third-party `script-src` or `connect-src` exceptions).
- Strips cookies, `Authorization`, and `X-Gofastr-*` headers before forwarding so your users' session tokens never reach the analytics vendor.
- Avoids domain-based ad-blocker rules by serving from a neutral path on your own host (default `/__gofastr/t/...`).
- Under the default CSP's Trusted Types enforcement, load the vendor SDK as a server-rendered tag (`RegisterExternalScript` of its relay path, after your bootstrap) instead of creating a `<script>` from a string, and give the scripts the SDK loads itself a narrow `default` policy: `trustedTypes.createPolicy("default", {createScriptURL})` admitting only same-origin URLs under the relay's assets route, with `"default"` listed in `SecurityHeadersConfig.TrustedTypesPolicies` (see [Security](security.md#trusted-types)).
- Remember to exempt the relay mount from global CSRF middleware (`auth.WithCSRFSkipPaths("/__gofastr/t/")`) because analytics beacons are cookie-free POSTs.

### Your own bootstrap script

A small script of your own (the analytics bootstrap, a consent check) goes in as a same-origin file, never inline. Serve the bytes with `uihost.ScriptHandler(js)`, which sets a strong ETag and caches immutably when the request's `?v=` matches the content hash. Name the URL with `uihost.ScriptURL(path, js)`, which appends that hash. Register it with `UIHost.RegisterExternalScript`, which adds a `<script defer src>` after `runtime.js` on every full page:

```go
//go:embed analytics.js
var analyticsJS []byte

app.Router().Get("/analytics.js", uihost.ScriptHandler(analyticsJS))
if err := host.RegisterExternalScript(uihost.ScriptURL("/analytics.js", analyticsJS)); err != nil {
	return err
}
```

`RegisterExternalScript` takes only an absolute same-origin path, returns nil for a path already registered, and returns an error once the host has rendered a page, so call it during setup or from a plugin's `Init`.

### Gate it on consent

Analytics that sets cookies or tracks visitors needs the visitor's consent first in many places. Declare the bootstrap as a [`battery/consent`](consent.md) script instead of registering it with `RegisterExternalScript`: it then loads only on pages whose visitor granted its category, and never after Reject all.

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/battery/consent"
var analyticsJS []byte
var _ = consent.New
-->
```go
cookies := consent.New(consent.Config{
	PolicyVersion: "1",
	PolicyHref:    "/cookies",
	Categories:    []consent.Category{{Name: "analytics", Label: "Analytics", Description: "Counts visits."}},
	Scripts:       []consent.Script{{Category: "analytics", Name: "bootstrap", JS: analyticsJS}},
})
_ = cookies
```

Mount `cookies.Banner` as a route area of the root layout and register the battery; [Cookie consent](consent.md) has the rest. A server-side pageview (Recipe 2) can check `cookies.Granted(r, "analytics")` before it records anything tied to the visitor.

## Recipe 2: Zero-vendor server-side pageviews and events

For prototypes and small-to-medium apps, recording key business events directly in SQLite or PostgreSQL takes ~30 lines of Go and gives you 100% accuracy (unaffected by ad blockers or JS failures):

1. Declare an `analytics_events` entity with `CRUD: false` (Go-only, never directly writable over public CRUD) containing `event`, `path`, `user_id`, `tenant_id`, and `created_at`.
2. Record domain events (signups, upgrades, exports) in `AfterCreate` hooks or handlers, and pageviews in lightweight middleware (skipping `/__gofastr/`, static assets, and bots).
3. Aggregate daily rollups with a scheduled job (`framework.Scheduler` or `battery/queue` scheduler) into a small `daily_metrics` summary table so dashboard charts stay sub-millisecond.
4. Render dashboards with `ui.StatCard` and `ui.BarChart` / `ui.LineChart`, using `data-cui-poll` if you want periodic auto-refresh without SSE (see [Reactivity](reactivity.md)).

## Recipe 3: Operational metrics and traces

For request latency, error rates, and SQL/job timing — not product funnels — use GoFastr's OpenTelemetry and Prometheus hooks instead of building custom event tables. See [Observability](observability.md) and [Telemetry](telemetry.md).

## Common mistakes

- **Weakening your CSP to `'unsafe-inline'` just to paste an analytics snippet:** serve external scripts through `battery/relay` or `WithExtraScripts` instead.
- **Querying raw `analytics_events` with `GROUP BY` on every dashboard page load:** roll up daily aggregates in a cron/queue job once your table grows past tens of thousands of rows.
- **Logging raw PII (emails, IPs, query-string tokens) into analytics tables:** store hashed or bucketed values and register an eraser if any per-user analytics data is retained (see [Data export & erasure](data-export.md)).
- **Gating first-party relay beacons behind `RequireSession`:** drops all logged-out marketing traffic.
- **Loading analytics before consent:** a bootstrap registered with `RegisterExternalScript` or `WithExtraScripts` runs on every page before the visitor answers the banner. Declare it as a `consent.Script` so it loads only after a grant.
