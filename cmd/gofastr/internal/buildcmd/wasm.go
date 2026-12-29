package buildcmd

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/wasmcmd"
)

func (opts buildOptions) wasm() wasmcmd.Options {
	return wasmcmd.Options{Pkg: opts.pkg, Target: opts.target, Output: opts.output, EnvFile: opts.envFile}
}

func (opts buildOptions) env() []string {
	if opts.target == "" {
		return nil
	}
	return wasmcmd.Env
}

func (opts buildOptions) packages() []string {
	if opts.project == nil {
		return nil
	}
	return opts.project.Packages
}

func loadWasm(opts *buildOptions) bool {
	p, err := wasmcmd.LoadProject(context.Background(), opts.pkg)
	if err != nil {
		reportWasm(*opts, err)
		return false
	}
	opts.project = p
	return true
}

func canWriteWasm(opts buildOptions) bool {
	if opts.target == "" || opts.check {
		return true
	}
	public, err := wasmcmd.Preflight(opts.wasm())
	if err != nil {
		cli.Fail("%v", err)
		return false
	}
	if len(public) > 0 {
		cli.Warn("sw.js will hold the values of %s, and anyone who opens the app can read them. Leave out every secret.", strings.Join(public, ", "))
	}
	return true
}

// compileWasm returns nil when a package or the app's size stops the build.
func compileWasm(opts buildOptions) *wasmcmd.Compiled {
	cli.Info("Compiling %s for %s and checking its packages...", opts.pkg, opts.target)
	compiled, err := wasmcmd.Compile(context.Background(), opts.wasm())
	switch {
	case err != nil:
		reportWasm(opts, err)
		return nil
	case len(compiled.Findings) == 0:
		cli.Success("every package can work in a WebAssembly build (%s)", wasmcmd.Megabytes(compiled.Size()))
	default:
		cli.Warn("The app compiles (%s), but these packages call for what %s does not have. The calls fail when the app makes them:", wasmcmd.Megabytes(compiled.Size()), opts.target)
		printFindings(compiled.Findings)
	}
	if err := compiled.Fits(); err != nil {
		cli.Fail("%v", err)
		return nil
	}
	cli.Warn("A %s build is an experiment and not supported yet. Any release can change or break it, so do not depend on it for a live app.", opts.target)
	return compiled
}

func reportWasm(opts buildOptions, err error) {
	var broken *wasmcmd.Incompatible
	if !errors.As(err, &broken) {
		cli.Fail("%v", err)
		return
	}
	cli.Fail("The app cannot be built for %s. %d of its packages do not compile for WebAssembly:", opts.target, len(broken.Findings))
	printFindings(broken.Findings)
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
		cli.Printf("  Deploy it: cd %s && npx wrangler deploy\n", cli.ShellWord(c.Output))
	}
	return true
}
