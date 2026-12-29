package buildcmd

import (
	"fmt"
)

func printBuildUsage() {
	fmt.Println(`Usage: gofastr build [--no-generate] [--no-a11y] [--no-embed-check] [--no-contracts] [--allow-unverified-embeds] [--pkg=<path>] [-o=<output>] [--ldflags=<flags>]
       gofastr build --target=browser|cloudflare [--check] [--env-file=<path>] [flags above]

Run from the project root. Build runs codegen for a codegen: section,
an existing entities/client, or app endpoints. It then runs go vet,
the accessibility and .ui.go hydration-sandbox lints, the embed-surface
server-action gate, the contract gate (gofastr verify), and
go build -trimpath -ldflags="-s -w".

Run gofastr verify before building a screen app to refresh public page checks.
Set GOFASTR_SEO_URL to audit a running app during the build.

--no-generate             skip the codegen step
--no-a11y                 skip the accessibility gate (the .ui.go sandbox gate still runs)
--no-embed-check          skip the embed server-action gate
--no-contracts            skip ordinary contract findings (pending deferrals still block)
--allow-unverified-embeds keep proven violations fatal but downgrade a surface the analyzer cannot follow
--pkg=<path>              package to compile (default .); e.g. --pkg ./cmd/server
-o=<output>               binary output path (default bin/server); --output=<output> also works
--ldflags=<flags>         extra linker flags for native builds, appended to -s -w (merged with any -ldflags in GOFLAGS; incompatible with --target and --check)
--target=browser          compile to WebAssembly and write the static files that run the
                          app in the browser alone, to dist/browser or the -o directory
                          (experimental, not supported yet)
--target=cloudflare       compile to WebAssembly and write a Cloudflare Worker, to
                          dist/cloudflare or the -o directory (experimental, not
                          supported yet)
--check                   with --target: only report the packages that cannot work there
                          and a Worker over Cloudflare's size limit
--env-file=<path>         with --target=browser: the app's environment. Anyone can read it`)
}
