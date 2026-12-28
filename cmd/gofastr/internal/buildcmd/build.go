package buildcmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/check-embed/embedcheck"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/seoaudit"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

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
		cli.OsExit(1)
	}

	if err := project.ValidateBuildTarget(opts.pkg); err != nil {
		cli.Fail("Build target %q is invalid: %v", opts.pkg, err)
		cli.OsExit(1)
	}

	// Step 1: run the codegen extension protocol when a gofastr.settings.yml
	// is present, and rebuild entities/client and entities/endpoints.gen.go
	// when the app has them. App generation (gofastr generate app) is an
	// explicit, separate step: `gofastr build` does not guess an app spec.
	if !opts.noGenerate {
		discovery, err := codegen.DiscoverConfig(".")
		if err != nil {
			cli.Fail("Failed to load codegen config: %v", err)
			cli.OsExit(1)
		}
		// Same gate as `gofastr generate`: a discovered config's command
		// extension runs a binary this build never asked for.
		if err := codegen.CheckCommandExtensions(discovery); err != nil {
			cli.Fail("%v", err)
			cli.OsExit(1)
		}
		if buildGenerates(discovery.Found, ".") {
			cli.Info("Generating code...")
			appgen.GenerateProject(nil)
		}
	}

	// Step 2: go vet
	cli.Info("Running go vet...")
	vetCmd := exec.Command("go", "vet", "./...")
	vetCmd.Stdout = os.Stdout
	vetCmd.Stderr = os.Stderr
	if err := vetCmd.Run(); err != nil {
		cli.Fail("go vet found issues")
		cli.OsExit(1)
	}
	cli.Success("go vet passed")

	// Step 3: static accessibility lint. Enforced by default. The rules
	// are the WCAG floor the type system can already see (Alt on images,
	// Label on buttons/landmarks, …) and every finding ships with a fix
	// hint, so failing here is cheaper than failing a real user.
	// --no-a11y skips the gate for genuinely blocked builds.
	if !opts.noA11y {
		cli.Info("Checking accessibility...")
		if !buildA11yGate(".") {
			cli.Fail("Accessibility lint failed. Fix the findings above (guided), or skip once with --no-a11y")
			cli.OsExit(1)
		}
		cli.Success("accessibility lint passed")
	}

	// Step 3b: .ui.go hydration-sandbox lint. The sandbox rules forbid
	// goroutines, channels, type switches, and imports outside the safe
	// allow-list in client-hydrated .ui.go files: they break hydration at
	// runtime. This is a correctness floor (not a WCAG nicety), so unlike
	// a11y it is NOT skippable: no valid .ui.go violates it.
	cli.Info("Checking .ui.go sandbox...")
	if !buildSandboxGate(".") {
		cli.Fail(".ui.go sandbox lint failed. Move goroutines/channels/IO out of .ui.go (see findings above)")
		cli.OsExit(1)
	}
	cli.Success(".ui.go sandbox lint passed")

	// Step 4: embed surface server-action gate. G.serverAction is refused inside
	// a frame (the action registry is app-global, so honouring an embed grant
	// would let one surface's credential invoke any action), and framework/uihost
	// panics at boot when a surface's screen registers one. This catches it at
	// build time, with the same signal the boot walk uses. --no-embed-check
	// skips it for genuinely blocked builds.

	if !opts.noEmbedCheck {
		cli.Info("Checking embed surfaces for server actions...")
		if !buildEmbedGate("./...", opts.allowUnverifiedEmbeds) {
			cli.Fail("check-embed failed: an embeddable surface registers a G.serverAction, which is refused inside a frame. Fix the findings above, or skip once with --no-embed-check")
			cli.OsExit(1)
		}
		cli.Success("no embeddable surface registers a server action")
	}

	// Step 4b: enforce the configured threshold and all pending deferrals.
	if opts.noContracts {
		// Skipping the ordinary contract scan cannot release deferred work.
		cfg, err := contracts.LoadConfig(".", "")
		if err != nil {
			cli.Fail("contracts: %v", err)
			cli.OsExit(1)
			return
		}
		if len(cfg.Deferrals) > 0 && !checkBuildContracts(".", cfg, true) {
			cli.OsExit(1)
			return
		}
	} else {
		cli.Info("Verifying contracts...")
		if !buildContractsGate(".") {
			cli.Fail("Contract verification failed. Run `gofastr verify` for the full report.")
			cli.OsExit(1)
			return
		}
		cli.Success("contracts verified")
	}

	// Step 5: go build
	cli.Info("Compiling %s...", opts.pkg)
	buildCmd := exec.Command("go", "build", "-o", opts.output, opts.pkg)
	buildCmd.Stdout = os.Stdout
	buildCmd.Stderr = os.Stderr
	if err := buildCmd.Run(); err != nil {
		cli.Fail("Build target %q failed", opts.pkg)
		cli.OsExit(1)
	}

	elapsed := time.Since(start)
	cli.Success("Build completed in %s", elapsed.Round(time.Millisecond))
	cli.Printf("  Binary: "+cli.Bold("%s")+"\n", opts.output)
}

// buildContractsGate runs the contract analyzers for `gofastr build` and
// reports whether the build may proceed. It prints the same report
// `gofastr verify` does, so a developer who has only ever run `build`
// still learns the rule and the fix rather than a bare rejection.
func buildContractsGate(root string) bool {
	cfg, err := contracts.LoadConfig(root, "")
	if err != nil {
		cli.Fprintf(os.Stderr, "contracts: %v\n", err)
		return false
	}
	return checkBuildContracts(root, cfg, false)
}

func checkBuildContracts(root string, cfg *contracts.Config, onlyDeferred bool) bool {
	pass, err := contracts.NewPass(root, cfg)
	if err != nil {
		cli.Fprintf(os.Stderr, "contracts: %v\n", err)
		return false
	}
	pass.RequireSEO = !onlyDeferred
	if err := seoaudit.Refresh(pass); err != nil {
		cli.Fail("SEO audit: %v", err)
		return false
	}
	report, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		cli.Fprintf(os.Stderr, "contracts: %v\n", err)
		return false
	}
	if onlyDeferred {
		fmt.Print(report.FormatDeferred())
		for _, msg := range report.Errors {
			cli.Fail("%s", msg)
		}
		return report.PendingDeferrals() == 0 && len(report.Errors) == 0
	}
	// `gofastr verify --baseline-write` is how an existing app adopts
	// contracts: accept what is there, fail on what is added. The build
	// gate honours the same baseline for ordinary findings.
	baseline, baselineErr := contracts.ReadBaseline(filepath.Join(root, contracts.BaselineFileName))
	if baselineErr != nil {
		cli.Fprintf(os.Stderr, "contracts: %v\n", baselineErr)
		return false
	}
	if baseline != nil {
		report.ApplyBaseline(baseline)
	}
	if report.Passed() && report.Counts.Warnings == 0 && len(report.Deferred) == 0 {
		return true
	}
	fmt.Print(contracts.FormatText(report, contracts.TextOptions{Color: cli.StdoutIsTTY}))
	return report.Passed() && report.PendingDeferrals() == 0
}

// buildEmbedGate runs the embed-surface server-action check for `gofastr build`
// and reports whether the build may proceed. It scans pattern (the package
// graph being built) via the shared embedcheck driver, the same one the
// standalone cmd/check-embed CLI uses, so build-time and CLI findings are
// identical. On a violation it prints each finding with its fix hint.
func buildEmbedGate(pattern string, allowUnverified bool) bool {
	findings, unresolved, fset, err := embedcheck.CheckAll(pattern)
	if err != nil {
		cli.Fprintf(os.Stderr, "check-embed: %v\n", err)
		return false
	}
	// Print every note; fail only on the BLOCKING class.
	//
	// The boot-time walk in framework/uihost reads live component values, so a
	// child held in a field, whether through an interface, a map key, or an island
	// wrapper, is checked at Mount, and a note describing one is advisory.
	// The exception is a child CONSTRUCTED inside Render() whose type is in
	// another package: it does not exist as a value when the walk runs, and
	// its Actions() body is not in the analyzer's syntax tree. Neither gate
	// can vouch for it, so that one stops the build.
	//
	// Failing on every note was tried and reverted: it also rejected clean
	// island surfaces (the shape the app generator emits for every island block),
	// interface-typed fields the analyzer had already resolved, and the
	// fixture named for false positives, with no remedy available, since
	// "hold the child in a field" is impossible for a wrapper.
	var blocking int
	for _, u := range unresolved {
		cli.Fprintf(os.Stderr, "check-embed: %s: %s\n", fset.Position(u.Pos), u.Format())
		if u.Blocking {
			blocking++
		}
	}
	if len(findings) == 0 && (blocking == 0 || allowUnverified) {
		return true
	}
	if len(findings) > 0 {
		fmt.Fprintf(os.Stderr, "check-embed: %d embed surface(s) register a server action:\n\n", len(findings))
		for _, f := range findings {
			cli.Fprintf(os.Stderr, "%s: %s\n\n", fset.Position(f.Pos), f.Format())
		}
	}
	if blocking > 0 && !allowUnverified {
		cli.Fprintf(os.Stderr, "check-embed: %d embed surface path(s) could not be verified; see the notes above.\n"+
			"Hold the child in a field rather than building it in Render, or move its type into the surface's package. "+
			"If the surface genuinely cannot be analysed and you have verified it by hand, pass --allow-unverified-embeds.\n\n",
			blocking)
	}
	return false
}

// buildGenerates reports whether `gofastr build` runs codegen first: when
// a codegen config was found, or the app has derived files that need no
// config entry (entities/client, the settings endpoints).
func buildGenerates(configFound bool, dir string) bool {
	return configFound || appgen.AppClientPresent(dir) || appgen.AppEndpointsWanted(dir)
}
