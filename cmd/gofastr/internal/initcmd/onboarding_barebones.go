package initcmd

import (
	"bytes"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/agentscmd"
)

const barebonesMarker = agentscmd.BarebonesAgentsMarker

func barebonesAgentsMD() []byte {
	return []byte(barebonesMarker + `
# AGENTS.md: barebones GoFastr app

This app uses only GoFastr's standalone ` + "`core/`" + ` packages: ` + "`core/router`" + `,
` + "`core/handler`" + `, ` + "`core/render`" + ` and ` + "`core/dotenv`" + `. It has no framework app,
database, entities, UI host or batteries; ` + "`main.go`" + ` is the whole app.

## Run and test

- ` + "`go mod tidy`" + `: resolve dependencies.
- ` + "`go run .`" + `: start the server. ` + "`main.go`" + ` loads ` + "`.env.local`" + `
  and ` + "`.env`" + ` directly via ` + "`core/dotenv`" + ` (without ` + "`framework`" + `'s
  ` + "`.env.<APP_ENV>`" + ` stack) and reads ` + "`PORT`" + ` (` + "`localhost:8080`" + `);
  a bare port such as ` + "`8080`" + ` listens on every interface.
- ` + "`go test ./...`" + `: run the tests you add.
- ` + "`go build -o bin/app .`" + `: build a binary.

## Reference

- ` + "`gofastr docs core-packages`" + `: every ` + "`core/`" + ` package and what it is for.
  Use one before writing your own router, handler adapter, HTML builder or
  config loader.
- ` + "`gofastr docs --grep <term>`" + `: search the docs built into the CLI.

## When the app imports framework/ or battery/

Delete this file and run ` + "`gofastr agents init`" + `. It writes the framework's
AGENTS.md, with a row and a detail file for every primitive and battery.
` + "`gofastr init . --reinit`" + ` then adds the Claude Code skill and replaces the
stock CLAUDE.md.
`)
}

func barebonesClaudeMD() []byte {
	return []byte(`# CLAUDE.md: barebones GoFastr app

This app uses only GoFastr's standalone ` + "`core/`" + ` packages. Read
[AGENTS.md](AGENTS.md) for what it has and how to grow it.

- ` + "`go mod tidy`" + `: resolve dependencies on a fresh scaffold.
- ` + "`go run .`" + `: start the server on ` + "`PORT`" + ` from ` + "`.env`" + `.
- ` + "`go test ./...`" + `: run the tests.
- ` + "`gofastr docs core-packages`" + `: the ` + "`core/`" + ` package reference.
- Once the app imports ` + "`framework/`" + ` or ` + "`battery/`" + `: delete AGENTS.md, run
  ` + "`gofastr agents init`" + `, then ` + "`gofastr init . --reinit`" + `.
`)
}

func isBarebonesProject(dir string) bool {
	existing, err := agentscmd.ReadProjectFile(dir, "AGENTS.md")
	return err == nil && bytes.Contains(existing, []byte(barebonesMarker))
}
