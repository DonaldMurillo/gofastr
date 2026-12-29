package buildcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/check-embed/embedcheck"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/seoaudit"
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
	targetDir, err := project.BuildTargetDir(context.Background(), opts.pkg, opts.env()...)
	if err != nil {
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
	if !passesGates(opts, targetDir) || !compile(opts) {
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

func passesGates(opts buildOptions, targetDir string) bool {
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
			start: "Verifying contracts...", passed: "contracts verified",
			failed: "Contract verification failed. Run `gofastr verify` for the full report",
			run:    func() bool { return buildContractChecks(".", targetDir, opts.noContracts, opts.env()...) },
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
	if !runGo(buildArgs(opts, readGoFlags())...) {
		cli.Fail("Build target %q failed", opts.pkg)
		return false
	}
	return true
}

const defaultBuildLDFlags = "-s -w"

type ldflagSpec struct {
	pattern string
	args    string
}

func buildArgs(opts buildOptions, goflags string) []string {
	args := []string{"build", "-trimpath"}
	args = append(args, buildLDFlagArgs(goflags, opts.ldflags)...)
	return append(args, "-o", opts.output, opts.pkg)
}

func readGoFlags() string {
	if v, ok := os.LookupEnv("GOFLAGS"); ok {
		return v
	}
	cmd := exec.Command("go", "env", "GOFLAGS")
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func buildLDFlagArgs(goflags, extra string) []string {
	specs := applyExtraLDFlags(collapseSamePattern(goflagsLDFlagSpecs(goflags)), splitLDFlagPattern(extra))
	var out []string
	if !coversDefaultPackage(specs) {
		out = append(out, formatLDFlag("", defaultBuildLDFlags))
	}
	for _, s := range specs {
		out = append(out, formatLDFlag(s.pattern, joinLDFlags(defaultBuildLDFlags, s.args)))
	}
	return out
}

func goflagsLDFlagSpecs(goflags string) []ldflagSpec {
	var specs []ldflagSpec
	for _, field := range splitGoFlags(goflags) {
		flag, value, hasEq := strings.Cut(field, "=")
		if hasEq && (flag == "-ldflags" || flag == "--ldflags") {
			specs = append(specs, splitLDFlagPattern(value))
		}
	}
	return specs
}

func splitLDFlagPattern(raw string) ldflagSpec {
	s := strings.TrimSpace(raw)
	if s == "" || s[0] == '-' || s[0] == '\'' || s[0] == '"' {
		return ldflagSpec{args: s}
	}
	if i := strings.IndexAny(s, "= \t"); i > 0 && s[i] == '=' {
		return ldflagSpec{pattern: s[:i], args: strings.TrimSpace(s[i+1:])}
	}
	return ldflagSpec{args: s}
}

func collapseSamePattern(specs []ldflagSpec) []ldflagSpec {
	var out []ldflagSpec
	for i, s := range specs {
		if hasLaterPattern(specs[i+1:], s.pattern) {
			continue
		}
		out = append(out, s)
	}
	return out
}

func hasLaterPattern(rest []ldflagSpec, pattern string) bool {
	for _, s := range rest {
		if s.pattern == pattern {
			return true
		}
	}
	return false
}

func applyExtraLDFlags(specs []ldflagSpec, extra ldflagSpec) []ldflagSpec {
	if extra.pattern == "" && extra.args == "" {
		return specs
	}
	switch extra.pattern {
	case "":
		out := make([]ldflagSpec, 0, len(specs)+1)
		if !coversDefaultPackage(specs) {
			out = append(out, extra)
		}
		for _, s := range specs {
			out = append(out, ldflagSpec{pattern: s.pattern, args: joinLDFlags(s.args, extra.args)})
		}
		return out
	case "all":
		return applyAllExtraLDFlags(specs, extra.args)
	default:
		return applyScopedExtraLDFlags(specs, extra)
	}
}

func applyAllExtraLDFlags(specs []ldflagSpec, extraArgs string) []ldflagSpec {
	out := make([]ldflagSpec, 0, len(specs)+1)
	hasAll := false
	for _, s := range specs {
		if s.pattern == "all" {
			hasAll = true
		}
		out = append(out, ldflagSpec{pattern: s.pattern, args: joinLDFlags(s.args, extraArgs)})
	}
	if !hasAll {
		out = append([]ldflagSpec{{pattern: "all", args: extraArgs}}, out...)
	}
	return out
}

func applyScopedExtraLDFlags(specs []ldflagSpec, extra ldflagSpec) []ldflagSpec {
	inherited := ""
	out := make([]ldflagSpec, 0, len(specs)+1)
	for _, s := range specs {
		if s.pattern == "" || s.pattern == "all" || s.pattern == extra.pattern {
			inherited = s.args
		}
		if s.pattern == extra.pattern {
			continue
		}
		out = append(out, s)
	}
	return append(out, ldflagSpec{pattern: extra.pattern, args: joinLDFlags(inherited, extra.args)})
}

func coversDefaultPackage(specs []ldflagSpec) bool {
	for _, s := range specs {
		if s.pattern == "" || s.pattern == "all" {
			return true
		}
	}
	return false
}

func joinLDFlags(parts ...string) string {
	var nonEmpty []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	return strings.Join(nonEmpty, " ")
}

func formatLDFlag(pattern, args string) string {
	if pattern == "" {
		return "-ldflags=" + args
	}
	return "-ldflags=" + pattern + "=" + args
}

func splitGoFlags(s string) []string {
	var fields []string
	for i := 0; i < len(s); {
		for i < len(s) && isGoFlagSpace(s[i]) {
			i++
		}
		if i >= len(s) {
			break
		}
		field, next := nextGoFlagField(s, i)
		fields = append(fields, field)
		i = next
	}
	return fields
}

func isGoFlagSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func nextGoFlagField(s string, start int) (string, int) {
	if q := s[start]; q == '"' || q == '\'' {
		return consumeQuotedValue(s, start)
	}
	var b strings.Builder
	sawEq := false
	i := start
	for i < len(s) && !isGoFlagSpace(s[i]) {
		c := s[i]
		b.WriteByte(c)
		i++
		if !sawEq && c == '=' {
			sawEq = true
			if i < len(s) && (s[i] == '"' || s[i] == '\'') {
				val, next := consumeQuotedValue(s, i)
				b.WriteString(val)
				return b.String(), next
			}
		}
	}
	return b.String(), i
}

func consumeQuotedValue(s string, start int) (string, int) {
	q := s[start]
	if end := strings.IndexByte(s[start+1:], q); end >= 0 {
		return s[start+1 : start+1+end], start + end + 2
	}
	return s[start+1:], len(s)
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
	return buildContractChecks(root, root, false)
}

func buildContractChecks(root, target string, onlyDeferred bool, env ...string) bool {
	cfg, err := contracts.LoadConfig(root, "")
	if err != nil {
		cli.Fail("contracts: %v", err)
		return false
	}
	if !onlyDeferred || len(cfg.Deferrals) > 0 {
		evidenceRoot := root
		if len(cfg.Deferrals) > 0 {
			evidenceRoot = filepath.Dir(cfg.Path)
		}
		if !checkBuildContracts(evidenceRoot, target, cfg, onlyDeferred, env...) {
			return false
		}
	}
	if root == target {
		return true
	}
	local, err := contracts.LoadConfig(target, "")
	if err != nil {
		cli.Fail("contracts: %v", err)
		return false
	}
	if local.Path == cfg.Path || len(local.Deferrals) == 0 {
		return true
	}
	return checkBuildContracts(root, target, local, true, env...)
}

func checkBuildContracts(root, target string, cfg *contracts.Config, onlyDeferred bool, env ...string) bool {
	pass, err := contracts.NewPass(root, cfg)
	if err != nil {
		cli.Fail("contracts: %v", err)
		return false
	}
	pass.SEOPackage = "."
	if root != target {
		rel, err := filepath.Rel(pass.Root, target)
		if err != nil {
			cli.Fail("contracts: %v", err)
			return false
		}
		pass.SEOPackage = filepath.ToSlash(rel)
	}
	project.SelectBrowserFiles(pass, env...)
	pass.RequireSEO = !onlyDeferred
	if err := seoaudit.Refresh(pass); err != nil {
		cli.Fail("SEO audit: %v", err)
		return false
	}
	report, err := contractsrun.RunPass(pass, "", contracts.RunOptions{}, !onlyDeferred)
	if err != nil {
		cli.Fprintf(os.Stderr, "contracts: %v\n", err)
		return false
	}
	if onlyDeferred {
		cli.Print(report.FormatDeferred())
		for _, msg := range report.Errors {
			cli.Fail("%s", msg)
		}
		return report.PendingDeferrals() == 0 && len(report.Errors) == 0
	}
	if report.Passed() && report.Counts.Warnings == 0 && len(report.Deferred) == 0 {
		return true
	}
	fmt.Print(contracts.FormatText(report, contracts.TextOptions{Color: cli.StdoutIsTTY}))
	return report.Passed() && report.PendingDeferrals() == 0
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
		codegen.ErrCommandExtensionNotAllowed, d.CommandExtensionDetails(), cli.ShellWord(d.Path))
}
