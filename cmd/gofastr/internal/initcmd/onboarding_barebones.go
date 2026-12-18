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
AGENTS.md, with its rules and a row for every battery.
` + "`gofastr init . --reinit`" + ` then adds the Claude Code skill.
`)
}

const legacyStockBarebonesAgentsMD = "1fc2ad1c1fe797c65bdb4dc022e0e2daf31525075bd8bd38eacf9b7e80e7ed2f"

func isBarebonesProject(dir string) bool {
	existing, err := agentscmd.ReadProjectFile(dir, "AGENTS.md")
	return err == nil && bytes.Contains(existing, []byte(barebonesMarker))
}
