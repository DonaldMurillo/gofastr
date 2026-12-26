package buildcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/check-embed/embedcheck"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/contractsrun"
)

// RunBuild runs `gofastr build` and exits non-zero when a step fails.
func RunBuild(args []string) {
	if cli.HasHelpFlag(args) {
		printBuildUsage()
		return
	}
	fmt.Printf("\n  %s Building project...\n\n", cli.Bold("GoFastr"))

	start := time.Now()

	opts, err := parseBuildOptions(args)
	if err != nil {
		cli.Fail("%v", err)
		cli.OsExit(2)
		return
	}
	if !canWriteWasm(opts) || !opts.noGenerate && !opts.check && !generate() {
		cli.OsExit(1)
		return
	}
	if err := project.ValidateBuildTarget(context.Background(), opts.pkg, opts.env()...); err != nil {
		cli.Fail("Build target %q is invalid: %v", opts.pkg, err)
		cli.OsExit(1)
		return
	}
	if opts.check {
		if compileWasm(opts) == nil {
			cli.OsExit(1)
		}
		return
	}
	if !passesGates(opts) || !compile(opts) {
		cli.OsExit(1)
		return
	}
	cli.Success("Build completed in %s", time.Since(start).Round(time.Millisecond))
	cli.Printf("  Output: "+cli.Bold("%s")+"\n", opts.output)
}

func generate() bool {
	plan, err := appgen.PlanGenerate(appgen.GenerateOptions{})
	if err != nil {
		if errors.Is(err, codegen.ErrCommandExtensionNotAllowed) {
			cli.Fail("%s", buildCommandExtRefusal(plan.Discovery))
		} else {
			cli.Fail("Failed to load codegen config: %v", err)
		}
		return false
	}
	if plan.HasWork() {
		cli.Info("Generating code...")
		plan.Run()
	}
	return true
}

type gate struct {
	skip                  bool
	start, passed, failed string
	run                   func() bool
}

func passesGates(opts buildOptions) bool {
	for _, g := range []gate{
		{
			skip: opts.target == "", start: "Checking that every package compiles for WebAssembly...", passed: "every package compiles",
			failed: "The app does not build for WebAssembly. See `gofastr docs wasm`",
			run:    func() bool { return loadWasm(&opts) },
		},
		{
			start: "Running go vet...", passed: "go vet passed", failed: "go vet found issues",
			run: func() bool { return vet(opts) },
		},
		{
			skip: opts.noA11y, start: "Checking accessibility...", passed: "accessibility lint passed",
			failed: "Accessibility lint failed. Fix the findings above (guided), or skip once with --no-a11y",
			run:    func() bool { return buildA11yGate(".") },
		},
		{
			start: "Checking .ui.go sandbox...", passed: ".ui.go sandbox lint passed",
			failed: ".ui.go sandbox lint failed. Move goroutines/channels/IO out of .ui.go (see findings above)",
			run:    func() bool { return buildSandboxGate(".") },
		},
		{
			skip: opts.noEmbedCheck, start: "Checking embed surfaces for server actions...", passed: "no embeddable surface registers a server action",
			failed: "check-embed failed: an embeddable surface registers a G.serverAction, which is refused inside a frame. Fix the findings above, or skip once with --no-embed-check",
			run:    func() bool { return buildEmbedGate(opts.allowUnverifiedEmbeds, opts.env(), opts.packages()...) },
		},
		{
			skip: opts.noContracts, start: "Verifying contracts...", passed: "contracts verified",
			failed: "Contract verification failed. Run `gofastr verify` for the full report, or skip once with --no-contracts",
			run:    func() bool { return buildContractsGate(".") },
		},
	} {
		if g.skip {
			continue
		}
		cli.Info("%s", g.start)
		if !g.run() {
			cli.Fail("%s", g.failed)
			return false
		}
		cli.Success("%s", g.passed)
	}
	return true
}

func compile(opts buildOptions) bool {
	if opts.target != "" {
		compiled := compileWasm(opts)
		return compiled != nil && writeWasm(compiled)
	}
	cli.Info("Compiling %s...", opts.pkg)
	if !runGo("build", "-trimpath", "-ldflags=-s -w", "-o", opts.output, opts.pkg) {
		cli.Fail("Build target %q failed", opts.pkg)
		return false
	}
	return true
}

func vet(opts buildOptions) bool {
	if opts.project != nil {
		return opts.project.Vet(context.Background(), os.Stderr) == nil
	}
	return runGo("vet", "./...")
}

func runGo(args ...string) bool {
	cmd := exec.Command("go", args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run() == nil
}

func buildContractsGate(root string) bool {
	report, err := contractsrun.RunPipeline(root, "", contracts.RunOptions{}, true)
	if err != nil {
		cli.Fprintf(os.Stderr, "contracts: %v\n", err)
		return false
	}
	if report.Passed() && report.Counts.Warnings == 0 {
		return true
	}
	fmt.Print(contracts.FormatText(report, contracts.TextOptions{Color: cli.StdoutIsTTY}))
	return report.Passed()
}

func buildEmbedGate(allowUnverified bool, env []string, patterns ...string) bool {
	findings, unresolved, fset, err := embedcheck.CheckAllIn(env, patterns...)
	if err != nil {
		cli.Fprintf(os.Stderr, "check-embed: %v\n", err)
		return false
	}
	return embedcheck.Verdict(os.Stderr, findings, unresolved, fset, allowUnverified)
}

func buildCommandExtRefusal(d codegen.Discovery) string {
	return fmt.Sprintf("%s: %s\n"+
		"Set GOFASTR_CODEGEN_ALLOW_COMMANDS=1 to allow commands from a discovered config, "+
		"or run gofastr generate --config %s and then gofastr build --no-generate",
		codegen.ErrCommandExtensionNotAllowed, d.CommandExtensionDetails(), shellWord(d.Path))
}

func shellWord(s string) string {
	plain := s != ""
	for i := 0; i < len(s) && plain; i++ {
		c := s[i]
		plain = c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_-./:@%+=,", c) >= 0
	}
	if plain {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
