# Server logs (`battery/log`)

`battery/log` wires structured JSON-line `slog` logging, access-log and panic-recovery middleware, lifecycle events (`app.start` / `app.stop`), optional HTTP error forwarding, and dev/admin MCP log-inspection tools into your `framework.App`.

## Quickstart

Zero-config (writes JSON lines to the OS state dir `$XDG_STATE_HOME/<app>/server.log` and calls `app.SetLogger` scoped to this app):

```go
app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "myapp"}))
app.RegisterPlugin(log.New(log.Config{}))
```

Container stdout JSON stream (recommended for Docker / Kubernetes / Cloud Run):

```go
app.RegisterPlugin(log.New(log.Config{
	Level: slog.LevelInfo,
	Sinks: []log.Sink{
		log.JSONSink(log.JSONOpts{}), // writes to os.Stdout
	},
}))
```

Other built-in sinks:
- `log.MustFileSink(path, log.FileOpts{MaxSize: 100 << 20, MaxBackups: 5})` — size-rotated file (`0600` default).
- `log.WebhookSink(url, log.WebhookOpts{BatchSize: 50, BatchInterval: time.Second, Headers: ...})` copies each entry into a bounded queue, so callers can reuse their buffers after `Write` returns. It drops the oldest entry under backpressure, retries 5xx responses and drops 3xx and 4xx responses.
- Custom `Sink` (`io.Closer` + `Write(entry []byte) error`):

<!-- gofastr:compile
import "io"
-->
```go
type Sink interface {
	io.Closer
	Write(entry []byte) error
}
```

In handlers and hooks, log through `App.Logger()`: the plugin installs its logger there with `App.SetLogger`, and it is never nil and does not depend on `slog.Default`. Pull the plugin itself via `framework.PluginGetAs[*log.Plugin](app.Plugins, "log")`. When `framework.WithTracing()` is enabled, passing `r.Context()` (`logger.InfoContext(r.Context(), ...)`) stamps top-level `trace_id` and `span_id` on every entry.

## Console output

`Config.Console` decides whether a colored, human-readable console sink is attached beside the other sinks:

- `log.ConsoleAuto` (the zero value): attached when stderr is a terminal and `NO_COLOR` is unset or empty.
- `log.ConsoleOn`: always attached, terminal or not.
- `log.ConsoleOff`: never attached automatically.

Under `gofastr dev`, stderr counts as a terminal when `gofastr dev` itself runs in one. The attached sink colors its output under the same terminal and `NO_COLOR` checks in every mode, so piping to a file drops the ANSI codes. An explicit `log.ConsoleSink(log.ConsoleOpts{...})` in `Sinks` sets its own writer and color.

## MCP debugging tools and metrics

- **MCP tools:** under `gofastr dev`, `log_recent`, `log_filter`, `log_metrics`, and `log_set_level` auto-enable as dev-implied tools for local agents (`GOFASTR_DEV_MCP=0` opts out; all four are withdrawn on a non-loopback bind). In production, opt in with `Config.EnableMCP: true` (and `AllowMCPMutation: true` for `log_set_level`), which requires a platform `admin` (the `admin` role / `role:admin` scope with no tenant) or a custom `Config.MCPGate`; explicit `Config.EnableMCP: true` keeps its read-tool gate on `log_recent`, `log_filter`, and `log_metrics` under `gofastr dev` even when `AllowMCPMutation` is off.
- **Searching the log file:** `log_filter` with `historical=true` looks past the in-memory ring into the default file sink's log file, newest entry first, until `limit` entries match. It reads back at most 32 MiB of that file, skips lines over 1 MiB and does not open rotated backups. When entries were left unsearched, the result carries `history_truncated: true` and a `note` that says which. A `level` filter compares custom levels too: `ERROR+4` is at or above `ERROR`.
- **Attributes named like a record field:** the log tools keep a record's own `time`, `level`, `msg` and, with `AddSource`, `source`. They give an attribute of the same name as `attr.time`, `attr.level`, `attr.msg` or `attr.source`.
- **Browser DevTools:** the Logs tab of the [DevTools panel](devtools.md#server-logs) follows the log through `log_filter`. Under `gofastr dev`, the access log leaves out the panel's `log_filter` calls, which carry `X-Gofastr-Devtools`. Any other call with that header is logged.
- **Metrics:** read drop/failure counters (`gofastr_log_post_stop_drops_total`, `gofastr_log_sink_write_failures_total`, `gofastr_log_webhook_dropped_total`, `gofastr_log_webhook_gave_up_total`) via `logp.Metrics()` or expose Prometheus text via `logp.MetricsHandler()`.
- **Error reporting:** set `Config.ErrorReporter` to `log.NewHTTPErrorReporter(url, opts)` to forward recovered `http.panic` events (and manual `logp.Reporter().Report(...)` calls) to an external collector with control bytes scrubbed. The panic value in a report is rendered with `textsafe.Recovered`: an error keeps its message, and a cyclic value becomes its Go type.

With no `Sinks`, logs go to a file under the state directory, and to the console only on a terminal. A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) with an ephemeral disk warns when that file is the only place logs go: set `Console: ConsoleOn` or add a sink on stdout. More than 1 replica on a `shared` disk also warns, since every replica would append to and rotate one file if the state directory is on it.

## Common mistakes

- **Setting `TrustForwardedFor` without understanding hop order:** `forwarded_for` joins all `X-Forwarded-For` lines (capped at 2 KiB), and client IP selection picks the rightmost trusted hop, never the spoofable leftmost address.
- **Setting a tiny `MaxSize` in production:** synchronous rotation on every few requests turns into a rename storm.
- **Configuring a `WebhookSink` without auth headers:** always pass `Headers["Authorization"]` when shipping logs over HTTP.
- **Expecting access logs for handlers that hang forever:** access logs emit after the response completes; keep request timeouts enabled.
