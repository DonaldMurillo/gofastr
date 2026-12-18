# Project structure

GoFastr does not force a directory layout. `gofastr init` scaffolds a flat project and expects structure to grow only as real boundaries appear—the same way idiomatic Go codebases evolve.

> **Start flat.** Don't create `cmd/`, `internal/`, and `services/` for a prototype. Extract packages when a real boundary shows up.

## What `gofastr init` creates

```text
myapp/
├── main.go                 # entrypoint and wiring (framework.MainFunc; plain core/router in barebones)
├── layout.go               # shared app.NewLayout shell (fullstack and ui templates)
├── screens.go              # HomeScreen and InteractiveScreen (fullstack and ui; minimal has HomeScreen only)
├── screens_auth.go         # /login and /register screens (fullstack template)
├── entities/               # Go entity declarations and RegisterMigrations (fullstack template)
│   └── entities.go
├── migrations/             # SQL migration directory for `./<app> migrate generate` (fullstack template)
├── static/                 # static assets (wired via uihost.WithStaticDir in fullstack and ui; empty folder in minimal)
├── gofastr.settings.yml    # CLI, contract, and worktree-isolation settings (fullstack, ui, and minimal)
├── .env, .gitignore        # local config/secrets (0600) and git ignores
├── go.mod
└── AGENTS.md, CLAUDE.md    # coding-agent onboarding; CLAUDE.md imports AGENTS.md (fullstack, ui, and minimal also add the host skill)
```

Run `go mod tidy` and `gofastr dev` from the project root to rebuild the app as you edit it.

Pick a smaller template with `--template`:

- `--template=ui`: keeps the shared layout, progressive hydration, signal, and server island while omitting the database, entities, and auth.
- `--template=minimal` (or `--no-entity`): scaffolds a single empty `HomeScreen` with no database or layout, matching [Get started](get-started.md).
- `--template=barebones` (alias `core`): writes a single `main.go` using standalone `core/` packages (`core/router`, `core/handler`, `core/render`, `core/dotenv`).

## How an app grows

### 1. Flat `package main` (prototypes and small apps)

Most prototypes and small apps stay flat at the module root: `main.go`, `screens.go` (and `screens_auth.go` when auth is enabled), custom routes or handlers, and optional `entities/`.

The [app generator](app-spec.md) uses the same flat layout. In a monorepo, use `--out=<dir>` to choose the project directory.

### 2. Domain packages under `internal/<domain>/`

When a feature develops real business logic—billing webhooks, custom workflows, background jobs—move it into a package named after the **domain**, not the technical layer:

```text
myapp/
├── main.go
├── screens.go
├── entities/
├── internal/
│   ├── billing/       # billing handlers, hooks, webhooks, invoice rules
│   ├── projects/      # project endpoints, permissions, queries
│   └── auth/          # custom policies and session helpers
├── migrations/
└── static/
```

Organize by feature (`billing/`, `projects/`), not by layer (`controllers/`, `services/`, `repositories/`). Everything for one domain stays together, and `internal/` keeps it private to your module.

### 3. `cmd/<name>/` when you ship a second binary

One binary stays at the repo root (`main.go`). The moment you add a separate worker, CLI, or migration binary, introduce `cmd/`:

```text
myapp/
├── cmd/
│   ├── server/main.go
│   └── worker/main.go
└── internal/…
```

## Mixing `core/`, `framework/`, and plain stdlib

Keep code for the same feature together. For example, `internal/billing/` can hold a `net/http` webhook handler, the SQL queries that record payments and the GoFastr screen that lists invoices.

## Common mistakes

- **Pre-building `cmd/` + `internal/` on day one.** It adds navigation overhead with nothing inside. Start flat; moving files later is mechanical.
- **Organizing by technical layer (`controllers/`, `services/`, `repositories/`).** In Go this scatters one feature across five folders. Group by domain instead.
