# Deployment

GoFastr apps compile to a single static binary with templates, runtime JS, and optional embedded migrations baked in. Build one binary, pass your environment variables, and run it.

## Building the binary

`go build` compiles your `main` package into one executable—no Node, no asset pipeline, no sidecar:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o app ./
./app                 # scaffolds default to localhost:8080 (or $PORT when read in main.go; App.Start takes an explicit addr)
```

`gofastr build` runs code generation, project-wide `go vet`, and the accessibility check before building. Pass `--pkg` when `main` lives under `cmd/`:

```bash
gofastr build
gofastr build --pkg ./cmd/server
```

- **WebAssembly:** `gofastr build --target=browser` and `--target=cloudflare` write the files that run the app in a browser or a Cloudflare Worker. Both are experiments and not supported yet. See [WebAssembly builds](wasm.md).
- **Go toolchain:** GoFastr targets `go 1.27.5` (minimum security floor for `crypto/x509`, `encoding/json`, `mime/multipart`, and `net/http` fixes, plus 1.27 stdlib features). With default `GOTOOLCHAIN=auto`, Go downloads it automatically.
- **SQLite vs. Postgres:** `CGO_ENABLED=0` works with pure-Go Postgres (`jackc/pgx` stdlib driver) and `modernc.org/sqlite`. If you use CGO `mattn/go-sqlite3`, build with `CGO_ENABLED=1` and run on a base image with libc.

## One server over SSH: `gofastr deploy`

For a single Linux server (with `sshd`, `systemd`, `bash`, and root or passwordless sudo), `gofastr deploy` cross-compiles the binary for the server's CPU (`x86_64`, `aarch64`, or 32-bit ARM: `armv6l`, `armv7l`, `armv8l`, so any Raspberry Pi), uploads it, and manages it as a systemd service—no agent or container runtime required:

```bash
gofastr deploy deploy@203.0.113.7 --name shop --domain shop.example.com --email ops@example.com
gofastr deploy status deploy@203.0.113.7 --name shop
gofastr deploy rollback deploy@203.0.113.7 --name shop
```

For HTTPS, first point the domain's A and AAAA records at the server, open TCP port 443 and install `curl` with a current CA bundle on the server. The CLI checks each address returned by your local resolver against the SSH target before it builds or uploads. Use a target hostname that resolves to both addresses for a dual-stack server. The CLI resolves the effective target hostname with `ssh -G`, so SSH config `HostName` overrides apply.

Repeat `--domain` for each DNS name. Use ASCII or punycode names without wildcards. This enables Let's Encrypt, accepts its [subscriber agreement](https://letsencrypt.org/repository/) and sets the systemd socket to port 443. The contact `--email` is optional. Use a current GoFastr app with socket activation and a single replica on persistent storage. Code that sets `framework.WithTLS` or `AppConfig.TLS` takes precedence.

For a first trial, add `--staging`. The staging certificates are untrusted. Deploy again without `--staging` for production. Each release saves the TLS settings separately from `--env-file`, so repeat the domain flags on each HTTPS deploy. A rollback restores the chosen release's settings. The service reuses certificates and account keys in `/var/lib/<name>/certs` across releases and keeps staging data in its `staging` subdirectory. Protect this directory as private key material.

For plain HTTP behind a proxy, omit `--domain`, for example `gofastr deploy deploy@203.0.113.7 --name shop --env-file prod.env --port 8080`.

Useful flags: `--keep` (releases retained, default 5), `--bin <file>` (deploy a prebuilt Linux binary), `--pkg` (main package if not `.`), `--ssh-port`, and `-i`.

What it configures on the host:

- `/opt/<name>/releases/<UTC-time>/<name>` and `/opt/<name>/current` symlink, plus per-release unit snapshots under `units/`.
- A non-login system user `<name>` and writable data directory `/var/lib/<name>` (`HOME` is `/var/lib/<name>` and `XDG_STATE_HOME` is `/var/lib/<name>/state`, so relative SQLite paths and [telemetry](telemetry.md) stay contained).
- `/opt/<name>/releases/<UTC-time>/env` from `--env-file`, readable only by root and the app's group. systemd reads `/opt/<name>/current/env`.
- `/etc/systemd/system/<name>.service` (auto-restarts on crash, starts on boot, forces `GOFASTR_ENV=production`) and `<name>.socket`.

If you omit `--env-file`, the new release copies the current release's env file. If that file is absent, it copies the legacy `/etc/<name>/env` if present or starts with an empty env file.

After starting a release, `gofastr deploy` waits for a 2xx response from `/healthz`. With `--domain`, the default wait is 120 seconds for certificate issuance. The server runs `curl` against loopback over HTTPS for every name, sending the requested hostname and verifying production certificates. With no domain flags, the default wait is 30 seconds. If that HTTP check encounters a TLS listener, it retries over HTTPS on loopback without certificate verification. Override the path with `--health` and the deadline with `--wait`. HTTPS checks require `curl` and bypass proxies. On failure, it rolls back to the previous release, prints the failing app logs, and exits non-zero.

### Zero-refusal restarts via socket activation

systemd owns the listening socket (`--port` on all interfaces) and hands it to `App.Start`. During a same-port deploy, rollback, or crash restart, incoming connections queue in the kernel socket instead of being refused, then get served once the new process starts. Switching ports—such as moving between plain HTTP and `--domain` on port 443—replaces the socket unit, so connections do not queue across that cutover.

Deploy leaves the firewall and multi-node orchestration to you. Let's Encrypt uses TLS-ALPN-01 on port 443. Set up a separate listener or proxy if you want HTTP redirects on port 80.

## Production Dockerfile

Multi-stage, distroless, non-root, pure-Go build (Postgres):

```dockerfile
# ---- build ----
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/app ./

# ---- runtime ----
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
ENV PORT=8080
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/app"]
```

Using CGO `mattn/go-sqlite3`? Build with `CGO_ENABLED=1` and run on `gcr.io/distroless/base-debian12` instead of `static`.

## Environment & secrets

GoFastr reads config from real process environment variables. `NewApp` also loads `.env` files at boot in every environment; real env vars always win, and you can disable `NewApp`'s file loading with `GOFASTR_DOTENV=off` (see [dotenv](dotenv.md)). Note that database, app-spec, and barebones scaffolds call `dotenv.LoadAndApply` directly in `main.go` before `NewApp` so `DATABASE_URL` is loaded before opening the DB—direct `dotenv.LoadAndApply` calls ignore `GOFASTR_DOTENV=off` unless your `main.go` guards them. Never commit `.env` files or bake them into container images—inject production secrets from your platform's secret store (Kubernetes Secrets, AWS Secrets Manager/SSM, Vault).

| Variable | Purpose |
|---|---|
| `PORT` | Read by scaffolded `main.go` (defaults to `localhost:8080` when unset; bare values like `8080` normalize to `:8080`). `App.Start` itself listens on the address passed to it and does not read `$PORT`. |
| `DATABASE_URL` | Read by your app and passed to `framework.WithDB`. |
| `APP_ENV` | Adds `.env.<APP_ENV>` to the dotenv load order whenever set. |
| `GOFASTR_SECRET` | HMAC signing key (≥32 chars) for `uihost` session tokens. Set it (or `framework.WithSecret`) before running multiple replicas; required with `WithFanout`. |
| `GOFASTR_SECRET_PREVIOUS` | Comma-separated previous `GOFASTR_SECRET` values for zero-downtime key rotation. |
| `GOFASTR_TLS_DOMAINS`, `GOFASTR_TLS_CACHE_DIR` | A comma-separated domain list enables AutoCert when the app has no explicit TLS config. Set the cache directory to a persistent path. |
| `GOFASTR_TLS_EMAIL`, `GOFASTR_TLS_STAGING` | Optional ACME contact and staging switch. Set the switch to `true` or `1` for staging, or `false`, `0`, or unset for production. |
| `GOFASTR_REPLICAS`, `GOFASTR_DISK`, `GOFASTR_SCALE_TO_ZERO` | The [deploy shape](#deploy-shape-check-the-setup-against-the-host) the boot checks the setup against. |
| `AuthConfig.JWTSecret` | Required in production (`DevMode=false`) when using `battery/auth`; `Init` fails closed if empty. |

### Memory limits and garbage collection

Outside dev mode, `NewApp` changes two Go runtime settings and `Run` returns unused boot memory to the operating system before it starts serving:

| Setting | Value | Left alone when |
|---|---|---|
| GC percent | `50` instead of Go's `100`: a smaller heap for more CPU time spent collecting | `GOGC` is set, or the app called `debug.SetGCPercent` before `NewApp` |
| Memory limit | On Linux, 80% of the smallest cgroup limit on the process when that limit is 64 MiB or more: the container's, a systemd unit's `MemoryMax`, or that of a slice above it | `GOMEMLIMIT` is set, or the app called `debug.SetMemoryLimit` before `NewApp` |

Set `GOGC=100` to get Go's own collection rate back, and `GOMEMLIMIT=off` to run without a memory limit. `GOMEMLIMIT` is a target the collector works towards, not a cap, so still give the container its own limit.

### Rotating secrets without logging everyone out

Both session and JWT keys support dual verification during a rotation window—sign with the new secret, verify against new **or** previous, wait one token lifetime, then drop the old secret:

- **`GOFASTR_SECRET`:** Set `GOFASTR_SECRET` to the new key and `GOFASTR_SECRET_PREVIOUS` to the old key (or pass `framework.WithSecretRotation(newSecret, oldSecret)` in Go). Deploy, wait one session TTL, then unset `GOFASTR_SECRET_PREVIOUS`. Note: `GOFASTR_SECRET` is used verbatim including whitespace; a single entry in `GOFASTR_SECRET_PREVIOUS` tolerates accidental trailing whitespace/newlines.
- **`AuthConfig.JWTSecret`:** Set `JWTSecret` to the new key and put the old one in `JWTPreviousSecrets`. Deploy, wait one `JWTExpiry` (default 1h), then remove `JWTPreviousSecrets`.

## Migrations

`App.Start` runs additive auto-migrations on boot (creating missing tables and adding missing columns—never drops, renames, or retypes). For controlled rollouts or destructive changes, use versioned migrations.

### Running migrations from the app binary

Pass versioned migrations to the app with `framework.WithMigrations` and end `main` with `framework.Main` instead of `app.Start`. The binary then has a `migrate` command:

```bash
./app                         # serve on addr; Start applies pending migrations first
./app migrate                 # apply the schema and exit without serving (same as: ./app migrate up)
./app migrate generate <name> # diff compiled Go schema against snapshot and write the next SQL file
```

`./app migrate` runs the same database steps as a boot: versioned migrations, then auto-migrate, seeds and the schema batteries add in `Init`. It exits `0` when the schema is current, `1` when a step fails, the app has no database or a signal stops it first, and `2` on an unknown `migrate` argument or when `migrate` is not the first argument. `./app migrate generate <name>` (or `go run . migrate generate <name>`) emits the next numbered `.sql` file directly from your compiled Go entity declarations with no `gofastr.yml`. It needs no `gofastr` CLI and no shell, so `./app migrate` works as a platform's pre-deploy or release command in the distroless image above. With `framework.Main`, setup code runs before `Main` inspects the command line, and an unrecovered panic there exits `2`. An app whose setup writes to the database before serving (`WithAuditLog`, `authMgr.Init`, `queue.NewDBQueue`) calls `framework.MainFunc(build)` instead: it reads the command line before it calls `build`, so `./app migrate --help` and a bad argument need no database, and an error or panic in `build` exits `1`. `gofastr init` (framework templates) and `gofastr generate app` write `main.go` that way, and their setup returns errors to `buildApp` instead of calling `log.Fatal`. The default `gofastr init` fullstack starter wires `WithMigrations` to its `RegisterMigrations` function; an app scaffolded by `gofastr generate app` passes no `WithMigrations` by default, so add `WithMigrations` to `buildApp` in `main.go` when you adopt versioned SQL files from `./app migrate generate` (or `gofastr migrate generate --from=gofastr.yml`). See [Migrations](migrations.md#versioned-migrations-in-the-app-binary) for the code.

Run it before the new release starts serving. Postgres takes an advisory lock and SQLite a lease row, so replicas that boot at the same time still apply each migration once.

### Running migrations with the CLI

Where the `gofastr` CLI and the `migrations/` directory are available, it runs the `.sql` files directly:

```bash
gofastr migrate up --db-url="$DATABASE_URL"
gofastr migrate status --db-url="$DATABASE_URL"
```

See [Migrations](migrations.md) for locking, checksums, and destructive-change rules.

## TLS & graceful shutdown

Most deployments terminate TLS at an ingress or reverse proxy and speak plain HTTP to the app.

On `SIGINT`/`SIGTERM`, `App.Start` drains cleanly via `App.Shutdown`:

1. `/readyz` immediately flips to `503` while the server keeps serving for the readiness grace (`framework.WithReadinessDrain`, default 5s, capped at half the shutdown deadline; skipped on loopback binds and `battery/service`). `/healthz` stays `200` until exit.
2. The listener stops accepting new connections (dropping idle speculative preconnects) and drains active requests up to `AppConfig.ShutdownTimeout` (default 15s on top of grace).
3. Long-lived connections end immediately so they don't stall shutdown: GET SSE streams (`text/event-stream`) have their context cancelled, `core/stream` WebSockets receive close code `1001` (with up to 2s for close handshakes), manually hijacked connections are closed, and in-flight cron jobs have their contexts cancelled.

If your process manages OS signals itself, set `AppConfig.DisableSignalHandling` and call `App.Shutdown` (idempotent) or `App.RunWithSignals`.

### Serving HTTPS from the app

When nothing sits in front of the app, `framework.WithTLS` (or `AppConfig.TLS`) terminates TLS 1.2+ with HTTP/2 directly. Pick exactly one certificate source:

```go
// Disk files (e.g., certbot); renewals are picked up automatically on the next handshake.
framework.WithTLS(framework.TLSConfig{
    CertFile: "/etc/letsencrypt/live/example.com/fullchain.pem",
    KeyFile:  "/etc/letsencrypt/live/example.com/privkey.pem",
})

// Automatic Let's Encrypt via TLS-ALPN-01 on :443 (no :80 listener required).
framework.WithTLS(framework.TLSConfig{AutoCert: &framework.AutoCertConfig{
    Domains:  []string{"example.com", "www.example.com"},
    CacheDir: "/var/lib/myapp/certs", // required to avoid hitting ACME rate limits on restart
    Email:    "ops@example.com",
}})
```

For an app on a home or office network, `framework.TLSConfig{LocalCA: &framework.LocalCAConfig{Dir: "/var/lib/myapp/ca"}}` issues the certificate from a private certificate authority that each device installs once; see [Local network](local-network.md#https-on-the-network-tlsconfiglocalca).

You can also pass a custom `*tls.Config` via `TLSConfig.Config` (TLS 1.2 minimum enforced; a `GetConfigForClient` callback cannot lower the outer `Config.MinVersion` or drop its configured `CipherSuites`). `AutoCert` refuses handshakes for unlisted hostnames; set `DirectoryURL` to Let's Encrypt staging while testing. Plain HTTP on the TLS port returns 400—run a separate `:80` listener or proxy if you need HTTP→HTTPS redirects.

### HTTP versions

By default the server speaks HTTP/1.1, plus HTTP/2 over TLS. To accept unencrypted HTTP/2 (`h2c` prior knowledge) from an internal proxy, pass `framework.WithHTTPProtocols`:

```go
var p http.Protocols
p.SetHTTP1(true)
p.SetUnencryptedHTTP2(true)
app := framework.NewApp(framework.WithHTTPProtocols(p))
```

`Upgrade: h2c` and HTTP/3 are not supported.

## HTTP server timeouts

`App.Start` sets four `http.Server` connection deadlines by default:

| Field | Default | Purpose |
|---|---|---|
| `ReadHeaderTimeout` | 10s | Time to receive request headers (slowloris defense). Keep set. |
| `ReadTimeout` | 60s | Whole request read (headers + body). Caps upload time. |
| `WriteTimeout` | 60s | Whole response write. Caps every handler response. |
| `IdleTimeout` | 120s | Max idle time on keep-alive connections. |

Override any field via `framework.WithHTTPServerTimeouts` (or `AppConfig.HTTPServerTimeouts`). Each field is a `*time.Duration`. Leave it `nil` to keep the default. Zero disables `ReadTimeout` or `WriteTimeout`, while a zero `ReadHeaderTimeout` or `IdleTimeout` inherits `ReadTimeout`. A negative value disables the corresponding deadline.

<!-- gofastr:compile
stmt: _ = app
import "github.com/DonaldMurillo/gofastr/framework"
import "time"
-->
```go
app := framework.NewApp(framework.WithHTTPServerTimeouts(framework.HTTPServerTimeoutsConfig{
    WriteTimeout: new(2 * time.Minute),    // slow report handler
    ReadTimeout:  new(time.Duration(0)),   // disable for large uploads
}))
```

### Long-running requests & per-route budgets

Prefer raising `WriteTimeout` just enough for your slowest real endpoint instead of disabling it globally. When the active request budget (default 30s) reaches or exceeds the default write timeout, GoFastr raises an unset `WriteTimeout` to the budget plus 10s. `App.Start` rejects an explicit positive `WriteTimeout` at or below the active budget so the server can still send a buffered 504 response.

You can override the middleware timeout per route or group:

<!-- gofastr:compile
stmt: _ = app
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/core/router"
import "time"
-->
```go
app := framework.NewApp()
app.Router().SetRouteTimeout("GET", "/reports/{id}", 2*time.Minute)

admin := app.Router().Group("/admin")
admin.SetTimeout(5 * time.Minute)

app.Router().SetRouteTimeout("POST", "/exports", router.NoTimeout)
```

Note that `WriteTimeout` still caps the whole response, so a route budget above 60s also needs `WithHTTPServerTimeouts` raised. `AppConfig.DisableRequestTimeout` removes the timeout middleware (including per-route budgets) and zeroes unset `ReadTimeout`/`WriteTimeout`.

`app.Router().LongestBudget()` reports the longest budget a registered route is enforced under, and whether a route is exempt. With `WithIdempotency`, `Start` refuses a store whose in-flight TTL does not outlive that deadline (see [Idempotency](idempotency.md)), so raise the store's in-flight TTL (`middleware.WithMemoryIdempotencyInFlightTTL` / `WithSQLIdempotencyInFlightTTL`) together with a route budget.

### SSE and streaming

Because `WriteTimeout` bounds an entire response, SSE streams reconnect when it lapses. On `/__gofastr/sse`, `EventSource` reconnects automatically, so the 60s default works out of the box. For long-lived presence streams where you want fewer reconnects, raise `WriteTimeout` or set it to `0`. Flushing responses already bypass the per-request `Timeout` middleware (see [Reactivity](reactivity.md)).

## Deploy shape: check the setup against the host

Hosts differ in three ways that change how an app must be set up: how many copies of the app run at once, whether the disk keeps its files across a redeploy, and whether the host stops the app when no requests come. Tell the app with environment variables:

```bash
export GOFASTR_REPLICAS=2          # copies that run at once
export GOFASTR_DISK=ephemeral      # persistent, shared or ephemeral
export GOFASTR_SCALE_TO_ZERO=true  # the host stops the app while it is idle
```

On a platform, set them in its environment settings or `.env`.

`GOFASTR_DISK` takes three values:

- `persistent`: the files survive a redeploy, and each replica has its own disk (a server's disk, or a volume mounted on one replica).
- `shared`: persistent, and every replica mounts the same volume.
- `ephemeral`: the files are wiped on a redeploy (a container's own filesystem).

`GOFASTR_REPLICAS=0` or unset leaves the count undeclared. Each process declares the count of its own kind: a single `GOFASTR_ROLE=worker` process next to 3 serve replicas sets `GOFASTR_REPLICAS=1`, or its cron is refused.

Or declare it in code. A field set in `WithDeployShape` overrides its variable, which is then not read; a field left at its zero value is read from the variable. `ScaleToZero: true` in code turns scale to zero on, but `false` does not turn off `GOFASTR_SCALE_TO_ZERO=true`:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
-->
```go
app := framework.NewApp(
	framework.WithDeployShape(framework.DeployShape{Replicas: 2, Disk: framework.DiskEphemeral}),
)
framework.Main(app, ":8080")
```

The app checks its database against the shape before migrations, and the rest of its setup after every plugin and battery `Init`, which can add cron jobs or replace stores. A refusal stops the boot with an error that names each problem and its fix, so `./app migrate` in a pre-deploy step fails before the new release goes live. A warning is logged and the boot goes on. An app that declares no shape is not checked.

A refusal means the setup is wrong on that shape:

- a feature fails when its requests reach different replicas or cross a redeploy: a signed-in session, a setup wizard's token, an AutoCert challenge, two peers in one call;
- a record the app saved is missing on another replica, such as an upload, a task or a webhook subscription;
- a security check is weaker than configured, such as a nonce that can be spent again or a retried write that runs twice;
- work runs once per replica instead of once, such as a cron job;
- or work the app accepted is lost on a routine event of the shape (a redeploy of an ephemeral disk, a stop on a host that scales to zero) and no one is told, such as a queued job or a saved upload.

A warning means it works worse, for example:

- a limit is looser;
- a value stays stale until it expires or the app restarts, such as a cached value, a flag or a module toggle;
- a search index, a live update or a job reaches only one replica, and the data it comes from is still saved;
- history is lost;
- or state in progress is lost where the user sees it and can do it again, such as a session at a stop, a setup wizard's progress, an MCP list page after the first or an A2A task at a stop.

An in-memory SQLite database on a host that scales to zero is warned: an app that keeps its database in memory has chosen to lose it at a stop.

### What is checked

"Replicas" below means more than 1 replica.

**Database, secrets and the app's own state**

| Setup | Shape | Result |
| --- | --- | --- |
| SQLite database (file or in-memory) | replicas | refused: each copy has its own data, even on a shared disk |
| File-backed SQLite database | ephemeral disk | refused: the data is lost on redeploy (in-memory SQLite never touches disk, so 1 replica on an ephemeral disk is allowed) |
| In-memory SQLite database | scales to zero | warning: the data is lost at each stop |
| A mounted UI host (`uihost`) with no `GOFASTR_SECRET` or `WithSecret`, outside `GOFASTR_ROLE=worker` | replicas | refused: sessions signed on one replica fail on the others |
| `WithMCP` with no app secret | replicas | warning: an MCP list page after the first fails on another replica. With a secret every replica signs list cursors with the same key. |
| No `WithFanout` | replicas | warning: SSE push reaches only the browsers on the replica that sent it |
| `WithGrantStore` without `WithFanout` | replicas | refused: a revoked permission stays live on the other replicas until they restart |
| Registered modules without `WithDB` | replicas | refused: each replica has its own module toggles |
| Registered modules with `WithDB` but no `WithFanout` | replicas | warning: a toggle reaches the other replicas when they restart |
| `WithIdempotency` without `IdempotencyConfig.Store` | replicas | refused: a retry that reaches another replica runs the write again |
| `WithIdempotency` without `IdempotencyConfig.Store` | scales to zero | warning: a retry after a stop runs the write again |
| `app.Flags()` called before boot, on the default in-memory store | replicas | warning: a flag changed while the app runs changes on one replica |
| `WithA2A` with no `WithDB` and no `A2AConfig.Store` | replicas | refused: a task is unknown on the other replicas |
| `WithA2A` with no `WithDB` and no `A2AConfig.Store` | scales to zero | warning: tasks are lost at each stop |
| An embed host on `embed.NewMemoryBurnStore` | replicas | refused: a nonce spent on one replica can be spent again on another |
| `WithSetup` that would serve the setup wizard | replicas | refused: the wizard's token and progress live in one process |
| `WithSetup` that would serve the setup wizard | scales to zero | warning: progress is lost if the app stops before setup ends |
| TLS `AutoCert` | replicas | refused: each replica orders its own certificate, and a challenge sent to another replica fails |
| TLS `AutoCert` | ephemeral disk | refused: every redeploy orders new certificates and soon hits the issuer's rate limit |
| TLS `LocalCA` | replicas or ephemeral disk | warning: devices must trust a new CA for each replica or redeploy |

**Files, jobs and caches**

| Setup | Shape | Result |
| --- | --- | --- |
| `WithFileStorage(upload.NewLocalStorage(...))` | replicas, unless the disk is `shared` | refused: an upload saved on one replica is missing on the others |
| `WithFileStorage(upload.NewLocalStorage(...))` | ephemeral disk | refused: uploads are lost on redeploy |
| `WithFileStorage(storage.NewMemoryStorage())` | replicas or scales to zero | refused |
| `AddCron` scheduler without `WithLeaderElection`, in a process that runs workers | replicas | refused: each job runs once per replica |
| `AddCron` scheduler | scales to zero | warning: jobs do not fire while the app is stopped |
| `AddQueue(queue.NewScheduler(...))`, in a process that runs workers | replicas | refused: each schedule queues its job once per replica. `queue.NewDurableScheduler` holds a lease. |
| `AddQueue(queue.NewScheduler(...))` | scales to zero | warning |
| `queue.NewMemoryQueue`, when the app holds it (the admin battery, a `Scheduler`, `AddDeployShapeChecker`) | scales to zero | refused: queued jobs are lost at each stop |
| `queue.NewMemoryQueue`, when the app holds it | replicas | warning: a job runs only on the replica that queued it |
| `search.NewMemory` in the search battery | replicas or scales to zero | warning: each replica finds only what was indexed through it, and a stop loses the index |
| `cache.NewMemoryCache`, when the app holds it (the cache battery, `AddDeployShapeChecker`) | replicas | warning: a `Delete` reaches one replica; the others serve the old value until it expires |
| `ratelimit.NewLimiter` without `Config.Store`, added with `AddDeployShapeChecker` | replicas or scales to zero | warning: each replica admits the full budget |

**Batteries**

| Setup | Shape | Result |
| --- | --- | --- |
| `battery/auth` with any in-memory store (sessions, 2FA, passkeys, link and code tokens), `AllowInMemoryStores` or not, outside `GOFASTR_ROLE=worker` | replicas | refused: users are signed out, lose 2FA or get invalid links on another replica |
| `battery/auth` with any in-memory store | scales to zero | warning: the stores are emptied at each stop |
| `battery/auth` rate limiters without a `Store` | replicas or scales to zero | warning, naming each limiter: a guesser gets as many tries per replica |
| OAuth replay in memory or SQLite, including a separate replay database | replicas | refused: each replica would have independent replay records. Use shared PostgreSQL or a shared custom store. |
| OAuth replay in a SQLite file | ephemeral disk | refused: redeploy loses replay records |
| OAuth replay in memory, including in-memory SQLite | scales to zero | warning: stopping loses replay records |
| `auth.OAuth2Plugin` with no `StateSecret` | replicas | refused: a sign-in started on one replica fails its callback on another |
| `auth.OAuth2Plugin` with no `StateSecret` | scales to zero | warning: a sign-in under way at a stop fails its callback |
| `webhook.NewMemoryStore` or `webhook.NewMemoryInboundStore` | replicas or scales to zero | refused: subscribers, retries and envelopes stay in one process |
| `rtc.Signaler` without `WithFanout` | replicas | refused: peers in one room on different replicas never meet |
| `semantic` index not on `semantic.NewPgVector` | replicas | warning: a document added through one replica is not found through another |
| `semantic` index | ephemeral disk with `Options.Path`, or scales to zero without it | warning: the index is lost |
| `semantic` index with `Options.Path` | replicas on a `shared` disk | warning: if the path is on the shared disk, the second replica fails with `ErrIndexLocked` |
| `battery/log` default file sink with the console off | ephemeral disk | warning: logs are lost and the host's log view is empty |
| `battery/log` default file sink | replicas on a `shared` disk | warning: if the file is on the shared disk, every replica appends to and rotates it |
| `battery/telemetry` | ephemeral disk | warning: history is lost on redeploy |
| `battery/telemetry` | replicas on a `shared` disk | warning: if `Config.Dir` is on the shared disk, every replica writes the same day files |
| `battery/telemetry` with alerts on | replicas | warning: each replica alerts on its own share of traffic |
| `battery/telemetry` with `Heartbeat` | scales to zero | warning: the monitor reports an outage while the app is stopped |

[Scaling](scaling.md) lists the per-process state the check cannot see.

### How a component is checked

A type that keeps state in one process or on the local disk says how it fits a shape: it implements `CheckDeployShape`. The types are in `core/deploy`, so a package below the framework can implement it; `framework.DeployShape`, `framework.DeployFinding` and `framework.DeployShapeChecker` are the same types.

The app asks:

1. every registered plugin and battery that implements it;
2. every mounted component (`app.Mount`);
3. the values it holds: file storage, the flag, idempotency and A2A stores, the mounted embed host, and each queue given to `AddQueue`;
4. each checker added with `app.AddDeployShapeChecker(c)`.

A `GOFASTR_ROLE=worker` process answers only `/healthz` and `/readyz`, so it skips mounted components, the embed host and the idempotency and A2A stores. It still asks file storage, the flag store and the queues, which jobs use.

A component that holds another asks it in turn: the cache battery asks its cache, the search battery its backend, a `queue.Scheduler` its queues, the admin battery its queues, the webhook API its manager, the auth manager its plugins. A holder of your own calls `deploy.Ask(v, shape)`, which skips a value that is not a checker or is a nil pointer (`deploy.NilPointer`). A checker held in two places is asked once, and a finding equal to an earlier one is reported once.

The `WithSetup` wizard is judged only in a process that serves it: `./app migrate`, a static export and a `GOFASTR_ROLE=worker` process skip it.

The flag store is checked when the app has one at boot. `app.Flags()` called first inside a handler builds the default store after the check, so that store is not checked. A checker that panics fails the boot with an error that names it.

A component wired by hand in `OnStart` is not held by the app, so add it:

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/battery/queue"
import "github.com/DonaldMurillo/gofastr/framework"
var app *framework.App
-->
```go
q := queue.NewMemoryQueue(4)
app.AddDeployShapeChecker(q)
app.OnStart(func(context.Context) error { q.Start(); return nil })
```

A component of your own implements the method:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
type uploads struct{ local bool }
-->
```go
func (u *uploads) CheckDeployShape(s framework.DeployShape) []framework.DeployFinding {
	if !u.local || s.Disk != framework.DiskEphemeral {
		return nil
	}
	return []framework.DeployFinding{{
		Refuse:  true,
		Problem: "Uploads on the local disk are lost on every redeploy.",
		Fix:     "Store uploads in S3-compatible storage.",
	}}
}
```

Test it with `core/deploy/deploytest`. `Run` fails unless the findings for each shape have exactly the verdicts listed, in order, and each has a problem and a fix:

<!-- gofastr:compile
import "testing"
import "github.com/DonaldMurillo/gofastr/core/deploy"
import "github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
type uploads struct{ local bool }
func (u *uploads) CheckDeployShape(deploy.Shape) []deploy.Finding { return nil }
-->
```go
func TestUploadsDeployShape(t *testing.T) {
	deploytest.Run(t, &uploads{local: true}, []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Persistent}, Want: nil},
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, Want: []string{deploytest.Refuse}},
	})
}
```

`deploytest.Grid(replicas, scaleToZero, both)` builds the four cases a store kept in memory is judged on: 1 replica on an ephemeral disk, which must fit, then 2 replicas, 1 replica that scales to zero, and 2 that scale to zero, with the verdicts for each:

<!-- gofastr:compile
import "testing"
import "github.com/DonaldMurillo/gofastr/core/deploy"
import "github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
type store struct{}
func (s *store) CheckDeployShape(deploy.Shape) []deploy.Finding { return nil }
-->
```go
func TestStoreDeployShape(t *testing.T) {
	deploytest.Run(t, &store{}, deploytest.Grid(
		[]string{deploytest.Refuse},
		[]string{deploytest.Warn},
		[]string{deploytest.Refuse, deploytest.Warn},
	))
}
```

## Multi-replica deployments, health & metrics

- **Scaling out:** Sessions, rate limits, cron, in-memory queues, and SSE push are process-local by default. See [Horizontal scaling](scaling.md) before running more than one replica.
- **Health probes:** `/healthz` and `/readyz` (including DB checks when configured) are registered automatically. See [Health checks](health-checks.md).
- **Observability:** Enable `framework.WithMetrics()` for Prometheus `/metrics` (scrape internally—it is unauthenticated by design) and `framework.WithTracing()` for OpenTelemetry. See [Observability](observability.md).

## Pre-launch checklist

- [ ] `CGO_ENABLED` matches your DB driver (`0` for `pgx`/`modernc`, `1` for `go-sqlite3`).
- [ ] `AuthConfig.JWTSecret` set from env (not dev fallback).
- [ ] `GOFASTR_SECRET` set before running multiple replicas (required with `WithFanout`).
- [ ] `GOFASTR_REPLICAS` and `GOFASTR_DISK` set to what the host gives the app, so the boot refuses a setup that does not fit it ([deploy shape](#deploy-shape-check-the-setup-against-the-host)).
- [ ] Migrations run as a deploy step (`./app migrate` or `gofastr migrate up`), or additive auto-migrate accepted for a single replica.
- [ ] `/healthz` and `/readyz` wired in your orchestrator; `/metrics` restricted to internal network.
- [ ] TLS terminated at ingress or configured via `framework.WithTLS`.
- [ ] Database backups (`pg_dump` or SQLite `.backup` / `VACUUM INTO`) scheduled and restore tested.
- [ ] `WriteTimeout` / `ReadTimeout` fit your slowest report, export, AI, or upload route.

## Common mistakes

- **Shipping `.env` files in container images.** `.env` is for local dev only—inject production secrets via real environment variables, set `GOFASTR_DOTENV=off` to disable `NewApp`'s dotenv loader, and remove or guard any direct `dotenv.LoadAndApply` call in `main.go`.
- **Expecting boot auto-migrate to drop or rename columns.** Auto-migrate is additive only. Destructive changes require `./app migrate generate <name>` (or `gofastr migrate generate --from=gofastr.yml`) and `./app migrate` / `gofastr migrate up`.
- **CGO flag and base image mismatch.** `CGO_ENABLED=0` fails with `mattn/go-sqlite3`, and a `CGO_ENABLED=1` binary crashes on `distroless/static` (missing libc—use `base-debian12`).
- **Booting production auth without `JWTSecret`.** With `DevMode=false`, `auth.Init` fails closed instead of minting an ephemeral key.
- **Slow endpoints dying at 60s.** The server `WriteTimeout` defaults to 60s regardless of handler `ctx` deadlines. Raise it via `WithHTTPServerTimeouts` for reports, exports, or LLM endpoints.
