# On-disk logs and traces (`battery/telemetry`, experimental)

> **Experimental:** `battery/telemetry` is a zero-infrastructure observability **plugin** that writes structured request logs and OpenTelemetry traces to local daily files on disk — inspectable offline with `gofastr telemetry` even when the server is stopped. It does **not** configure OTLP or Prometheus export (see [Observability](observability.md) for external OTel/Prometheus export).

## Quickstart

Register `battery/telemetry` as a plugin with `app.RegisterPlugin(...)` alongside `framework.WithTracing()`:

<!-- gofastr:compile
import "database/sql"
var db *sql.DB
-->
```go
import (
	"os"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/telemetry"
	"github.com/DonaldMurillo/gofastr/framework"
)

app := framework.NewApp(
	framework.WithConfig(framework.AppConfig{Name: "myapp"}), // names the storage directory
	framework.WithDB(db),
	framework.WithTracing(),
)

app.RegisterPlugin(telemetry.New(telemetry.Config{
	Retention:         14 * 24 * time.Hour, // default: 14 days (applies to all daily files, including visitors)
	SampleRate:        0.05,                // default: 5% of ordinary traces; failed/slow always kept
	SlowThreshold:     500 * time.Millisecond,
	Release:           "",                  // default: auto-detected 8-char vcs.revision from build info
	NoVisitorTracking: false,               // default: false (counts unique/new users via pseudonymous sketches)
	VisitorCookie:     false,               // default: false (opt-in stateless 1-bit gf_seen=1 boolean cookie)
	Heartbeat:         os.Getenv("TELEMETRY_HEARTBEAT_URL"), // optional dead-man switch ping
}))
```

Default storage location: `telemetry/` under your app's local state directory (`$XDG_STATE_HOME/<app>` or `~/.local/state/<app>`, override with `Config.Dir`; `Init` fails when neither `Config.Dir` nor `AppConfig.Name` is set). `MaxDiskBytes` (default 5 GiB) bounds the rotatable daily files (bounded auxiliary state files such as `telemetry.key`, `visitors.bloom`, and `triage.json` are excluded so small caps never disable writes), and `MaxMemoryBytes` (default 32 MiB) bounds buffered unfinished traces.

Register the plugin before `battery/log` and send log lines to it with `log.Config{Sinks: []log.Sink{tel.LogSink()}}`. Lines logged before its `Init` are dropped (counted in `Stats().LinesDropped`).

## Files on disk

One JSON-lines file per kind per UTC day, named `<kind>-YYYYMMDD.jsonl`:

| File | Holds |
|---|---|
| `logs-YYYYMMDD.jsonl` | log lines, with `trace_id` and `span_id` inside a traced request |
| `traces-YYYYMMDD.jsonl` | kept traces: every failed or slow one, plus `SampleRate` of the rest |
| `stats-YYYYMMDD.jsonl` | every request counted by minute and route, kept or not; rates, status classes, deploy markers, and p50/p95/p99 percentiles come from here, not from the sampled traces |
| `visitors-YYYYMMDD.jsonl` | per-minute HyperLogLog sketches and new/arrival counts for unique & new users; pruned by `Retention` and `MaxDiskBytes` alongside the other daily files. Visitor sketches, cookies, and Bloom filters never store raw user IDs, IPs, emails, or tokens (existing access logs and traces retain their own path/address recording behavior) |
| `host-YYYYMMDD.jsonl` | CPU, memory, disk and process readings, once a minute (CPU and memory on Linux only) |

Additional local state files (`0600`): `telemetry.key` (32-byte local HMAC key used in RAM to pseudonymize account IDs before feeding HyperLogLog / Bloom sketches; written atomically, quarantined as `telemetry.key.corrupt.<ts>` if wrong length, and left untouched with an ephemeral RAM fallback + warning if unreadable so startup is never blocked and permissions fixes keep the original key), `visitors.bloom` (256 KiB two-generation sliding Bloom filter tracking up to ~130k active accounts per rolling window — promoting returning accounts across rotations; inactive accounts past a full rotation or active sets well past ~130k may recount as new), and `triage.json` (single-process operator issue triage state: open, resolved, muted, with regressed derived automatically when a resolved issue recurs; corrupt files are quarantined as `triage.json.corrupt.<ts>` keeping the latest 3 backups, while transient descriptor errors like `EMFILE` warn without touching the file). Unlike daily `*-YYYYMMDD.jsonl` files, `telemetry.key` and `visitors.bloom` persist across restarts and outlive `Retention`. Because `Config.Dir` is single-writer per process, two processes sharing one directory would overwrite each other's `triage.json` (`CheckDeployShape` warns when `replicas > 1` on a shared disk).

Finished days are sealed into `*.jsonl.gz` blocks with an `.idx` beside them. Read them with `zcat` or `gofastr telemetry`; never write to the directory yourself. Old days go by `Retention` and `MaxDiskBytes`.

Requests under `/__gofastr/`, `/core-ui/` and the prefixes in `Config.QuietPaths` are kept only when they fail or are slow, and are left out of the request counts. `Plugin.QuietPaths()` returns the full list.

Inspect the files anytime with the CLI (pass `--app <name>` or `--dir <path>`):

```bash
gofastr telemetry stats --app myapp --since 24h
gofastr telemetry requests --app myapp --failed --slow 500ms
gofastr telemetry logs --app myapp --level error
gofastr telemetry request --app myapp <trace-id>
```

## Times on the screens

The screens write times in the reader's browser zone, in UTC until the browser has said which, and on the clock their locale uses. Set `telemetryui.Config.Time` to a `browserzone.Display` to change the default zone or clock. Inside the admin, `admin.Config.Time` sets the default. Each reader can choose others on the admin's [account page](admin.md#customizing-the-admin), and that choice wins over both. It holds in that browser for every page of this host that writes its times through [`browserzone`](i18n.md#plurals-errors-and-formatting); other pages keep their own. Day files are still cut at midnight UTC.

## Alerts, MCP tools & external OTel

- **Built-in alerts:** checks `Config.Alerts` every 15s and delivers transitions to `Config.Notify` (disable with `NoAlerts: true`). Two rules are on by default: 10 failed requests within 5 minutes (`telemetry.AlertFailed`), and the disk holding the directory 90% full (`telemetry.AlertDisk`, whose `AtLeast` is a percentage and which takes no `Within` or `Route`). Rules of your own replace both. Each transition is logged as `telemetry.alert` (ERROR when firing, INFO when resolved). `telemetry.WebhookNotifier(url)` posts to Slack, Discord, Teams or Mattermost:
  ```go
  telemetry.Config{
  	Alerts: []telemetry.AlertRule{{Name: "checkout failing", Kind: telemetry.AlertFailed, AtLeast: 5, Route: "POST /checkout"}},
  	Notify: telemetry.WebhookNotifier(os.Getenv("ALERT_WEBHOOK_URL")),
  }
  ```
- **Issues:** failed requests are grouped by route, status and error, with numbers and IDs set aside. The error is the first failed span's, else the first ERROR line logged with the request's context, else the status text. Log `slog.ErrorContext(ctx, "payment failed", "err", err)` before answering 500 so the issue names the cause. A panic keeps its value and call stack.
- **Heartbeat:** set `Config.Heartbeat` to a monitor's check-in URL (Healthchecks, Cronitor). The app requests it once a minute; the monitor notices when the check-ins stop. An app cannot report its own death.
- **Unique & new users (pseudonymous sketches):** Enabled by default (`NoVisitorTracking: true` turns it off). Authenticated principals are observed via `handler.TrackUser` without extra middleware wiring, pseudonymized in RAM with a local `0600` HMAC-SHA256 key (`telemetry.key`), and fed into per-minute HyperLogLog sketches (for Unique, Active Now, and Users Affected) and a 256 KiB two-generation sliding `visitors.bloom` filter (for New accounts, holding up to ~130k active accounts per rolling window and promoting returning regulars across restarts; accounts inactive past a full rotation or active sets past ~130k may recount as new). Raw user IDs, IPs, emails, and tokens are never written to visitor files, though anyone holding both `Config.Dir` (`telemetry.key` + sketches) and a candidate ID can test membership; `telemetry.key` and `visitors.bloom` persist across restarts and outlive `Retention`. Service accounts are excluded. Anonymous browsers are counted using `Sec-Fetch-Site` arrival counts and daily-rotating RAM-only ephemeral hashes + an in-RAM 32 KiB daily deduplication filter (so repeat visits by one browser count as one new anonymous user per day, while multi-day windows sum per-day anonymous visitors; on busy days the daily anonymous filter undercounts new visitors by roughly 3.5% at 60k, 12% at 100k, and 38% at 200k); zero cookies are emitted by default so `battery/cache` continues serving cache HITs. Set `VisitorCookie: true` to opt in to a stateless 1-bit `gf_seen=1` (`HttpOnly; SameSite=Lax`, plus `Secure` over HTTPS / trusted proxy) cookie for cross-day returning-anonymous detection; note that responses emitting `Set-Cookie` are not stored by `battery/cache` and may require cookie-notice disclosure depending on your jurisdiction. Quiet paths, background polls (`X-Gofastr-Poll`, `/_rows/`, `/_part/`, `/_card/`), and known bots are excluded so open tabs never inflate active users.
- **Admin UI & Dashboard card:** `telemetryadmin.Pages(tel, "/admin")` mounts Overview (live-minute cockpit + Needs Attention inbox, period deltas, deploy markers, p99 & route time share, machine dials, and alerts/storage health), Requests (4xx/5xx/search filters, clickable latency heatmap, interactive waterfall with span inspector and N+1 SQL warning), Issues (status filter, affected-user counts, detail panel, and Resolve/Mute/Reopen triage), and Logs (volume histogram, `-word` exclusion, JSON inspector, and ±30s context). Add `telemetryadmin.DashboardCard(tel, "/admin")` to `admin.Config.Cards` for a 15s-polled platform-only health summary on the admin dashboard.
- **MCP debug tools:** set `EnableMCP: true` (or leave it `false` to auto-enable on loopback under `gofastr dev`) to expose `telemetry_stats` (including `p99_us`, `s2xx`–`s5xx`, `visitors`, `release`, `storage_bytes`, `sealed_days`, and live-minute data), `telemetry_issues` (including `triage_status` and `users_affected`), `telemetry_requests` (supporting `search` and `status_class`), `telemetry_request`, and `telemetry_logs`. Asked what is breaking, call `telemetry_issues` first. When `EnableMCP: true`, only an `admin` with no tenant may call them by default (override with `Config.MCPGate`), and the `gofastr dev` loopback bypass is disabled. When `EnableMCP` is `false` and `gofastr dev` auto-enables telemetry tools, registration uses `mcp.WithDevImplied()` instead of `Config.MCPGate` (any app-wide `framework.WithMCPGate` still applies, and non-loopback binds withdraw dev-implied tools); set `EnableMCP: true` to enforce `Config.MCPGate`.
- **Combining with external OTLP export:** `battery/telemetry` installs its own OTel `TracerProvider` by default. If you also configure an external OTLP `TracerProvider` (e.g., Grafana/Honeycomb/Jaeger), set `ExternalTracerProvider: true` and add `tel.SpanProcessor()` to your provider. Never call `otel.SetTracerProvider` as well.

A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) warns about telemetry on an ephemeral disk (history is lost on redeploy), on more than 1 replica on a `shared` disk (every replica would write the same day files if `Config.Dir` is on it), on more than 1 replica with alerts on (each replica alerts on its own share of traffic), and on a host that scales to zero with a `Heartbeat` (the monitor reports an outage while the app is stopped).

## Common mistakes

- **Calling `app.RegisterBattery(telemetry.New(...))`:** `battery/telemetry` is a plugin — register it with `app.RegisterPlugin(...)`.
- **Expecting `battery/telemetry` to export to an OTLP collector or `/metrics`:** it writes local files on disk. Wire an OTel SDK exporter for OTLP and `framework.WithMetrics()` for Prometheus (see [Observability](observability.md)).
- **Registering `battery/telemetry` without `framework.WithTracing()`:** request spans won't be emitted unless tracing middleware is enabled.
- **Forgetting `ExternalTracerProvider: true` when using your own OTel provider:** without it, `battery/telemetry` overwrites the global OTel `TracerProvider`.
