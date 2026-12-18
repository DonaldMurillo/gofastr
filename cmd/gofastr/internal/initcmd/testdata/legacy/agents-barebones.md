<!-- gofastr-template: barebones -->
# AGENTS.md: barebones GoFastr app

This app uses only GoFastr's standalone `core/` packages: `core/router`,
`core/handler`, `core/render` and `core/dotenv`. It has no framework app,
database, entities, UI host or batteries; `main.go` is the whole app.

## Run and test

- `go mod tidy`: resolve dependencies.
- `go run .`: start the server. `main.go` loads `.env.local`
  and `.env` directly via `core/dotenv` (without `framework`'s
  `.env.<APP_ENV>` stack) and reads `PORT` (`localhost:8080`);
  a bare port such as `8080` listens on every interface.
- `go test ./...`: run the tests you add.
- `go build -o bin/app .`: build a binary.

## Reference

- `gofastr docs core-packages`: every `core/` package and what it is for.
  Use one before writing your own router, handler adapter, HTML builder or
  config loader.
- `gofastr docs --grep <term>`: search the docs built into the CLI.

## When the app imports framework/ or battery/

Delete this file and run `gofastr agents init`. It writes the framework's
AGENTS.md, with a row and a detail file for every primitive and battery.
`gofastr init . --reinit` then adds the Claude Code skill and replaces the
stock CLAUDE.md.
