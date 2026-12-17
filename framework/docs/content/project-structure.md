# Project structure

GoFastr does not force a directory layout. `gofastr init` scaffolds a flat project and expects structure to grow only as real boundaries appear—the same way idiomatic Go codebases evolve.

> **Start flat.** Don't create `cmd/`, `internal/`, and `services/` for a prototype. Extract packages when a real boundary shows up.

## What `gofastr init` creates

```text
myapp/
├── main.go                 # entrypoint, wiring, and framework.MainFunc
├── screens.go              # sample home screen (package main)
├── screens_auth.go         # /login and /register screens (skipped with --no-entity)
├── entities/               # optional Go entity declarations (skipped with --no-entity)
│   └── entities.go
├── migrations/             # versioned SQL migrations (skipped with --no-entity)
├── static/                 # static assets (serve via uihost.WithStaticDir)
├── gofastr.settings.yml    # CLI and contract settings
├── .env, .gitignore        # local secrets (0600) and git ignores
├── go.mod
└── AGENTS.md, CLAUDE.md, DESIGN.md, .agents/, .claude/skills/gofastr-host/SKILL.md  # coding-agent onboarding
```

Run `gofastr dev` from the project root to rebuild the app as you edit it.

If you want a completely barebones start without the sample entity, auth screens, or database wiring, run `gofastr init myapp --no-entity`—or skip `init` altogether and import `core/` packages in a single `main.go`.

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
