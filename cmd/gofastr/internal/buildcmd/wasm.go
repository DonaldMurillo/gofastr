package buildcmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/wasmcmd"
)

// compileWasm returns nil when a package stops the build.
func compileWasm(opts buildOptions) *wasmcmd.Compiled {
	cli.Info("Compiling %s for %s and checking its packages...", opts.pkg, opts.target)
	compiled, err := wasmcmd.Compile(context.Background(), wasmcmd.Options{
		Pkg: opts.pkg, Target: opts.target, Output: opts.output, EnvFile: opts.envFile,
	})
	var broken *wasmcmd.Incompatible
	switch {
	case errors.As(err, &broken):
		cli.Fail("The app cannot be built for %s. %d of its packages do not compile for WebAssembly:", opts.target, len(broken.Findings))
		printFindings(broken.Findings)
		return nil
	case err != nil:
		cli.Fail("%v", err)
		return nil
	case len(compiled.Findings) == 0:
		cli.Success("every package can work in a WebAssembly build (%s)", wasmcmd.Megabytes(compiled.Size()))
	default:
		cli.Warn("The app compiles (%s), but these packages call for what %s does not have. The calls fail when the app makes them:", wasmcmd.Megabytes(compiled.Size()), opts.target)
		printFindings(compiled.Findings)
	}
	return compiled
}

func printFindings(findings []wasmcmd.Finding) {
	for _, f := range findings {
		cli.Printf("  - %s\n", f)
	}
	fmt.Println()
}

func writeWasm(c *wasmcmd.Compiled) bool {
	kept, err := c.Write()
	if err != nil {
		cli.Fail("%v", err)
		return false
	}
	for _, name := range kept {
		cli.Info("Kept your %s", name)
	}
	switch c.Target {
	case "browser":
		cli.Printf("  Serve it from the root of an https origin, or from localhost, with any static file server.\n")
	case "cloudflare":
		cli.Printf("  Deploy it: cd %s && npx wrangler deploy\n", shellWord(c.Output))
	}
	return true
}
