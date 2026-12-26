# Observability (tracing, metrics, and log correlation)

GoFastr integrates with OpenTelemetry and structured logging through a thin opt-in layer: `framework.WithTracing()`, `battery/telemetry`, and `battery/log`. If you don't enable tracing, overhead is zero and no telemetry exporter dependencies are pulled in.

## Quickstart

Trace every HTTP request:

```go
app := framework.NewApp(
	framework.WithDB(db),
	framework.WithTracing(),
)
```

Cron runs and queue jobs are traced whenever a `TracerProvider` is installed, with or without `WithTracing()`. SQL needs its database opened with [`tracing.OpenDB`](#spans-for-sql-jobs-and-outbound-calls).

Configure an OpenTelemetry `TracerProvider` for external OTLP export (or register the [`battery/telemetry`](telemetry.md) plugin for zero-infra local files on disk). Every incoming HTTP request starts a root span named by method and matched route pattern (never raw paths with high-cardinality IDs).

## Trace-correlated logs

When `framework.WithTracing()` is enabled alongside [`battery/log`](log.md), every log line written with a traced request context (`logger.InfoContext(r.Context(), ...)`) automatically carries top-level `trace_id` and `span_id` fields — including `http.access` entries — so you can jump straight from a log line to its full distributed trace.

## Spans for SQL, jobs, and outbound calls

What each part records:

- **HTTP requests:** root server span with method, route template, status code, and error recording on 5xx.
- **SQL queries:** open your DB with `tracing.OpenDB` or wrap its driver with `tracing.WrapConnector` (`core/tracing`) to record each statement as a child span of the `ctx` you pass, named by its first keyword, with the database system and the query text. Literals are redacted and parameters are left out, so no user data or secret reaches a span. Pair with `framework/slowquery` to log slow queries above a threshold. On failure the slow query log records an `err` category and may include `sqlstate` or a numeric `driver_code`. It omits the driver message. To see the statements of one request or job in your own code, pass its context through `tracing.WithStatements(ctx, fn)`: `fn` gets each statement's text, duration and error, with or without a tracer. That text keeps its literals, so keep it on the machine.
- **Finished requests:** `middleware.Observe(fn)` calls `fn` once per request with the status, duration, and any panic with its stack.
- **Background jobs (`battery/queue`):** each attempt starts a fresh root trace named `process <job type>` (with the job ID, lane, and attempt number); `Enqueue` injects `traceparent` into job metadata and workers attach an OpenTelemetry span link back to the producer trace (`gofastr.queue.producer_trace_id`), preserving end-to-end causality from HTTP request to worker execution without merging worker spans into the HTTP trace.
- **Cron jobs (`framework.Scheduler`):** each firing starts a root trace named `cron <job name>` and marks the span failed on returned error or panic.
- **Outbound HTTP / webhooks:** propagate `traceparent` headers on outbound calls using `otelhttp` or your configured propagator.

## Health, metrics, and runtime stats

- **Probes:** `/healthz` (liveness) and `/readyz` (parallel dependency checks with 5s deadline; see [Health checks](health-checks.md)).
- **Prometheus metrics:** enable app HTTP RED metrics with `framework.WithMetrics()`, which mounts an **unauthenticated `/metrics`** endpoint directly on the main app router (serving DB pool and [statement cache](statement-cache.md) counters as well; incompatible with `WithoutDefaultMiddleware`). Block `/metrics` at your reverse proxy or mount `middleware.MetricsHandler` (and `battery/log`'s `logp.MetricsHandler()`) on a separate internal listener instead. (`battery/telemetry` writes local log/trace files on disk and does not mount Prometheus or OTLP exporters.)
- **Dev & admin introspection:** `AppConfig.DebugEndpoints` mounts `/.debug/stats` and `/.debug/goroutineleak` (admin-gated), `framework.WithMCPIntrospection()` lets connected dev agents inspect routes, readiness, and routines via `/mcp`, and `framework.WithLiveAdminIntrospection(cfg)` provides a separate, explicit production opt-in for authenticated system administrators with redacted read-only diagnostics (`/.admin/introspect` and `admin_introspect` MCP tool) and audit logging (see [Agent-readiness](agent-ready.md)).

## Common mistakes

- **Using `context.Background()` inside handlers or hooks:** breaks the trace chain so SQL queries, jobs, and logs lose their `trace_id`. Always thread `r.Context()`.
- **Using raw request URLs as span or metric names:** `/users/123` and `/users/456` create unbounded cardinality. Stick to matched route templates (`/users/{id}`).
- **Exposing `/metrics` or `/.debug/*` publicly without auth:** `framework.WithMetrics()` mounts `/metrics` unauthenticated on the main router, so block it from public ingress or serve `middleware.MetricsHandler` on an internal listener or behind admin authentication.
- **Enabling tracing without calling `TracerProvider.Shutdown(ctx)` on exit:** buffered spans are lost on shutdown. Register shutdown via `app.OnStop` (handled automatically by `battery/telemetry`).
