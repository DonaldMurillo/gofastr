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
	Retention:     14 * 24 * time.Hour, // default: 14 days
	SampleRate:    0.05,                // default: 5% of ordinary traces; failed/slow always kept
	SlowThreshold: 500 * time.Millisecond,
	Heartbeat:     os.Getenv("TELEMETRY_HEARTBEAT_URL"), // optional dead-man switch ping
}))
```

Default storage location: `telemetry/` under your app's local state directory (`$XDG_STATE_HOME/<app>` or `~/.local/state/<app>`, override with `Config.Dir`; `Init` fails when neither `Config.Dir` nor `AppConfig.Name` is set), bounded by `MaxDiskBytes` (default 5 GiB) and `MaxMemoryBytes` (default 32 MiB).

Register the plugin before `battery/log` and send log lines to it with `log.Config{Sinks: []log.Sink{tel.LogSink()}}`. Lines logged before its `Init` are dropped (counted in `Stats().LinesDropped`).

## Files on disk

One JSON-lines file per kind per UTC day, named `<kind>-YYYYMMDD.jsonl`:

| File | Holds |
|---|---|
| `logs-YYYYMMDD.jsonl` | log lines, with `trace_id` and `span_id` inside a traced request |
| `traces-YYYYMMDD.jsonl` | kept traces: every failed or slow one, plus `SampleRate` of the rest |
| `stats-YYYYMMDD.jsonl` | every request counted by minute and route, kept or not; rates and percentiles come from here, not from the sampled traces |
| `host-YYYYMMDD.jsonl` | CPU, memory, disk and process readings, once a minute (CPU and memory on Linux only) |

Finished days are sealed into `*.jsonl.gz` blocks with an `.idx` beside them. Read them with `zcat` or `gofastr telemetry`; never write to the directory yourself. Old days go by `Retention` and `MaxDiskBytes`.

Requests under `/__gofastr/`, `/core-ui/` and the prefixes in `Config.QuietPaths` are kept only when they fail or are slow, and are left out of the request counts. `Plugin.QuietPaths()` returns the full list.

Inspect the files anytime with the CLI:

```bash
gofastr telemetry stats --since 24h
gofastr telemetry requests --failed --slow
gofastr telemetry logs --level error
gofastr telemetry request <trace-id>
```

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
- **MCP debug tools:** set `EnableMCP: true` (auto-enabled on loopback under `gofastr dev`) to expose `telemetry_stats`, `telemetry_issues`, `telemetry_requests`, `telemetry_request`, and `telemetry_logs`. Asked what is breaking, call `telemetry_issues` first. By default only an `admin` with no tenant may call them (override with `Config.MCPGate`); under `gofastr dev` a loopback caller may too.
- **Combining with external OTLP export:** `battery/telemetry` installs its own OTel `TracerProvider` by default. If you also configure an external OTLP `TracerProvider` (e.g., Grafana/Honeycomb/Jaeger), set `ExternalTracerProvider: true` and add `tel.SpanProcessor()` to your provider. Never call `otel.SetTracerProvider` as well.

A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) warns about telemetry on an ephemeral disk (history is lost on redeploy), on more than 1 replica on a `shared` disk (every replica would write the same day files if `Config.Dir` is on it), on more than 1 replica with alerts on (each replica alerts on its own share of traffic), and on a host that scales to zero with a `Heartbeat` (the monitor reports an outage while the app is stopped).

## Common mistakes

- **Calling `app.RegisterBattery(telemetry.New(...))`:** `battery/telemetry` is a plugin — register it with `app.RegisterPlugin(...)`.
- **Expecting `battery/telemetry` to export to an OTLP collector or `/metrics`:** it writes local files on disk. Wire an OTel SDK exporter for OTLP and `framework.WithMetrics()` for Prometheus (see [Observability](observability.md)).
- **Registering `battery/telemetry` without `framework.WithTracing()`:** request spans won't be emitted unless tracing middleware is enabled.
- **Forgetting `ExternalTracerProvider: true` when using your own OTel provider:** without it, `battery/telemetry` overwrites the global OTel `TracerProvider`.
