package buildcmd

import (
	"fmt"
)

// subcommand_usage.go collects the short --help usage blocks for the
// subcommands whose --help is routed in by main.ownsHelp. Each begins with
// the `Usage: gofastr <cmd>` line that TestSubcommandHelpIsCommandSpecific
// keys on; keep that anchor when editing.

func printBuildUsage() {
	fmt.Println(`Usage: gofastr build [--no-generate] [--no-a11y] [--no-embed-check] [--no-contracts] [--allow-unverified-embeds] [--pkg=<path>] [-o=<output>]

Runs the project-root codegen extension protocol (if gofastr.settings.yml has
a codegen: section), go vet, the static accessibility + .ui.go hydration-sandbox lints,
the embed-surface server-action gate, the contract gate (gofastr verify), then go build.

Screen apps need a current gofastr audit seo --url <origin> result.
Set GOFASTR_SEO_URL to audit a running app during the build.

--no-generate             skip the codegen step
--no-a11y                 skip the accessibility gate (the .ui.go sandbox gate still runs)
--no-embed-check          skip the embed server-action gate
--no-contracts            skip ordinary contract findings (pending deferrals still block)
--allow-unverified-embeds keep proven violations fatal but downgrade a surface the analyzer cannot follow
--pkg=<path>              package to compile (default .); e.g. --pkg ./cmd/server
-o=<output>               binary output path (default bin/server); --output= also works`)
}
