# CLAUDE.md: GoFastr host project

This project uses the [GoFastr](https://github.com/DonaldMurillo/gofastr) framework.

## Start here

- **[AGENTS.md](AGENTS.md)**: TOC of every framework primitive with trigger
  phrases. When your task matches a row, open the linked detail file under
  `.agents/` for the full shape/import/don't-reinvent breakdown.
- **[DESIGN.md](DESIGN.md)**: app-owned product direction. Complete its user
  task, density, hierarchy, composition, and mobile decisions before choosing
  UI components.
- **[.claude/skills/gofastr-host/SKILL.md](.claude/skills/gofastr-host/SKILL.md)**:
  auto-loaded skill that encodes the "reach for the battery first" rule and
  the import paths you need.

## Run the app while you work

Start `gofastr dev` once, in the background, and leave it running (run
`go mod tidy` first on a fresh scaffold if `go.sum` is missing). It
rebuilds the app on every save and reloads the open browser tab, so you
never restart the server between edits. `go run .` and a binary you build
and launch yourself never reload: `gofastr dev` is the only command that
sets `GOFASTR_DEV=1`. In linked git worktrees, `gofastr.settings.yml`
isolates the port and SQLite path, so open the URL `gofastr dev` prints.
Stop it when you finish.

## Framework docs (embedded in the CLI)

The `gofastr` binary ships with the full framework reference docs
built in: no internet needed, always matches your installed version.

- `gofastr docs`               : list every topic
- `gofastr docs <topic>`       : read a topic's full markdown
- `gofastr docs --grep <term>` : search across every topic
- `gofastr docs ui-composition-recipes`: choose a framework-native page composition

## Refreshing after a framework upgrade

`gofastr agents sync`: refreshes AGENTS.md and .agents/ detail files.

## Adding to this project

- **Add an entity**: import the SQLite driver
  (`_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"`), preload `.env`
  with `dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...)` before
  reading `DATABASE_URL`, pass the DSN through
  `runtimeIsolation.Database("sqlite3", dsn)` before `sql.Open`, attach the
  database with `framework.WithDB(db)` in `main.go`, and declare entities
  with `fwApp.Entity("<table>", entity.EntityConfig{...})`. Entity CRUD
  requires a signed-in session by default: wire `battery/auth` (and set
  `Scope: &entity.ScopeConfig{OwnerField: "user_id"}` for per-user data),
  or set `Exposure: &entity.ExposureConfig{Public: true}` for public data.
  Auto-migrate creates the table at boot; generate versioned SQL migrations
  from Go with `go run . migrate generate <name>` (against a local/dev
  `DATABASE_URL`) and embed `migrations/*.sql` from `package main` with
  `framework.WithMigrations(...)` (see `gofastr docs migrations`,
  `gofastr docs dotenv`, and `gofastr docs entity-declarations`).
- **Add a screen**: run `gofastr generate screen about`. It creates
  `screen_about.go` and adds `site.Register` to
  `main.go` when it can safely identify the mount. Edit the new screen
  and add navigation links where needed.
- `gofastr generate entity` and `gofastr generate app --add`
  extend app-spec projects, not this layout. See `gofastr docs app-spec`.
- **Add a component**: run `gofastr new component` to list copyable
  starters and `gofastr new component <slug>` (for example,
  `datatable`) to write a compiling starter directly into this package.
  Compose `framework/ui` components for styled UI, or pair
  `framework/headless` with an app-owned stylesheet
  (`<name>.style.css` + `gofastr generate styles`) for a custom
  design system. Use typed `core-ui/html` builders for content
  markup (`html.Paragraph`, `html.Nav`) instead of raw
  `render.Tag`. See `gofastr docs ui-new-components` and
  `gofastr docs ui-getting-started`.

## Quick reference

- `gofastr dev`           : dev server with hot-reload and dev MCP
- `gofastr verify`        : check app code against framework contracts
- `gofastr new component` : list or scaffold copyable UI component starters
- `gofastr build`         : verify and build production binary
- `gofastr docs`          : browse/search embedded framework docs
- `gofastr agents sync`   : refresh AI-agent onboarding files
- `gofastr theme init`    : scaffold a typed theme.go
- `gofastr docs get-started`: step-by-step tutorial
- `gofastr docs entity-declarations`: every entity option
