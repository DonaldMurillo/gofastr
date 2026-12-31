# Changelog

All notable changes to GoFastr. Follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) with semver-ish
calendar versions (`YYYY-MM-DD` per substantive release until the API
stabilises). Breaking changes are clearly marked with **BREAKING**.

Older releases live in [`changelog/`](changelog/), ten minor versions per
file: [v0.100–v0.109](changelog/v0.100-v0.109.md),
[v0.90–v0.99](changelog/v0.90-v0.99.md),
[v0.80–v0.89](changelog/v0.80-v0.89.md),
[v0.70–v0.79](changelog/v0.70-v0.79.md),
[v0.60–v0.69](changelog/v0.60-v0.69.md),
[v0.50–v0.59](changelog/v0.50-v0.59.md),
[v0.40–v0.49](changelog/v0.40-v0.49.md),
[v0.30–v0.39](changelog/v0.30-v0.39.md),
[v0.20–v0.29](changelog/v0.20-v0.29.md),
[v0.10–v0.19](changelog/v0.10-v0.19.md) and
[v0.3–v0.9](changelog/v0.3-v0.9.md). This file holds Unreleased and the
current ten. When a v0.N0.0 release ships, the ten before it move to
`changelog/` unchanged except for repo-relative links, which gain `../`;
`TestChangelogArchiveLayout` in `internal/upgrade` fails until they do.

Keep each entry to what changed and what a reader must do about it, in a
few lines, and link the PR or the docs page for the rest.

## [Unreleased]

### Fixed

- **A refused analyzer command names only the opt-ins you can use** ([#1328](https://github.com/DonaldMurillo/gofastr/issues/1328)).
  When `contracts.complexity.command` or `contracts.duplication.command` comes
  from a discovered settings file, `gofastr build`, `dev` and `defer` told you
  to pass `--allow-commands` or `--config`, which only `gofastr verify` takes.
  They now name `GOFASTR_CONTRACTS_ALLOW_COMMANDS=1` alone.
- **`gofastr audit code` lists the analyzers that did not run, and exits 1** ([#1328](https://github.com/DonaldMurillo/gofastr/issues/1328)).
  It and the `dev_verify` MCP tool dropped analyzer errors and could report
  "Clean" for a check that never ran. The errors are in the text report and
  under `errors` in the JSON. A CI job that passed with a refused or failing
  analyzer now fails: fix the analyzer, or set
  `GOFASTR_CONTRACTS_ALLOW_COMMANDS=1` to allow its command.
- **Paths in printed commands work in the Windows Command Prompt** ([#1328](https://github.com/DonaldMurillo/gofastr/issues/1328)).
  They are in double quotes there, since `cmd.exe` keeps single quotes as part
  of the path. A path holding `$` or a backtick keeps single quotes for
  PowerShell and Git Bash, so paste that one there.
- **`gofastr primitives` finds Python base classes the way Python does** ([#1328](https://github.com/DonaldMurillo/gofastr/issues/1328)).
  A nested test class took its base from any enclosing class body, so a cited
  test could be missed or accepted wrongly. Only the class body directly around
  it, then the module, is searched now.

## [0.111.0] - 2026-12-31

### Added

- **Accept the sessions of Clerk, WorkOS or another hosted service** ([#1070](https://github.com/DonaldMurillo/gofastr/issues/1070)).
  `auth.NewJWTSessions` checks the service's signed session token against its
  published keys, without an SDK, and plugs into `ExternalSessionMiddleware`.
  `auth.ClerkSessions` and `auth.WorkOSSessions` hold the settings, and the
  `ExternalSessionProvider` interface lets an app change the service in one
  place. See [the guide](https://github.com/DonaldMurillo/gofastr/blob/v0.111.0/framework/docs/content/auth.md#accept-clerk-workos-or-another-services-token).

## [0.110.0] - 2026-12-31

### Changed

- **`gofastr audit model install` needs no `--file` or `--url`.** It downloads
  the UI audit model, or the code audit model with `--code`, from a pinned
  release and checks its SHA-256. Passing both flags now exits 2. See
  [the UI audit guide](https://github.com/DonaldMurillo/gofastr/blob/v0.110.0/framework/docs/content/audit-ui.md).
- **`gofastr verify --audit`, the post-edit hook and `dev_verify` use the local
  code audit model** when one is installed, as `gofastr audit code` does. Set
  `GOFASTR_CODE_AUDIT_MODEL=off` to keep the built-in checks only.

### Fixed

- **A popover no longer jumps the first time it opens.** One anchored to its
  button stays unseen until it is placed, and a second click on that button
  closes it.
- **[Agent permissions](https://github.com/DonaldMurillo/gofastr/blob/v0.110.0/framework/docs/content/agent-permissions.md) work on
  Postgres.** The plugin created and read its tables with SQLite syntax, so an
  app on Postgres stopped at start. Changes to one company's permissions wait
  for each other there.
- **Overlay Tab containment and background isolation** ([#1371](https://github.com/DonaldMurillo/gofastr/pull/1371)) — `Tab` and `Shift+Tab` inside modals, intercepted drawers, pane overlays, and trapped disclosures now step explicitly across every control (including buttons, links, checkboxes, radio groups, open shadow roots, iframes, and media controls on WebKit) while preserving native segment navigation in date/time inputs and inner drawer traps. Intercepted drawers and sheets now isolate the page behind them with shared `inert` ownership until the last layer closes, allowing modal dialogs to escape cleanly. See [Runtime Contract](https://github.com/DonaldMurillo/gofastr/blob/v0.110.0/framework/docs/content/runtime-contract.md).
