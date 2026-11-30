package verifycmd

import (
	"fmt"
	goversion "go/version"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/internal/contractsrun"
	"golang.org/x/mod/modfile"
)

// RunVerify runs `gofastr verify` on args and exits 0 when the tree is
// clean, 1 on a finding at or above the fail-on severity and 2 on bad usage.
func RunVerify(args []string) {
	opts, err := parseVerifyArgs(args)
	if err != nil {
		failRun(slices.Contains(args, "--json"), "%v", err)
		cli.OsExit(2)
		return
	}
	if opts.help {
		printVerifyUsage()
		return
	}
	if opts.explain != "" {
		explainRule(opts.explain, opts.json)
		return
	}
	if opts.list {
		listRules(opts.json, opts.capabilities)
		return
	}
	if opts.baselineWrite && opts.sarifPath != "" {
		failRun(opts.json, "--baseline-write and --sarif cannot be combined; record the baseline and export SARIF in separate runs")
		cli.OsExit(2)
		return
	}

	if opts.baselineWrite && (len(opts.rules) > 0 || len(opts.capabilities) > 0 || len(opts.analyzers) > 0) {
		failRun(opts.json, "--baseline-write records the whole tree's accepted debt; combined with --rule or a capability filter it would erase every other rule's entries. Run it without filters")
		cli.OsExit(2)
		return
	}

	cfg, err := contracts.LoadConfig(opts.root, opts.configPath)
	if err != nil {
		failRun(opts.json, "%v", err)
		cli.OsExit(2)
		return
	}
	if opts.strict {
		cfg.FailOn = contracts.SeverityWarn
	}

	pass, err := contracts.NewPass(opts.root, cfg)
	if err != nil {
		failRun(opts.json, "%v", err)
		cli.OsExit(2)
		return
	}

	vet := &contracts.VetResult{}
	switch {
	case opts.noVet:
		vet.Skipped = "--no-vet"
	default:
		if !opts.json {
			cli.Info("Running go vet...")
		}
		vet.Ran = true
		out, suiteSkipped, ok := runGoVet(opts.root, opts.json)
		vet.Passed = ok
		vet.SuiteSkipped = suiteSkipped
		if !ok {
			vet.Output = out
			if opts.json {
				emitVetFailureJSON(pass.Root, cfg, vet)
			} else {
				cli.Fail("go vet found issues: fix those first")
			}
			cli.OsExit(1)
			return
		}
		if !opts.json {
			cli.Success("go vet passed")
		}
	}

	report, err := contracts.Run(pass, contracts.RunOptions{
		Capabilities: opts.capabilities,
		Analyzers:    opts.analyzers,
	})
	if err != nil {
		failRun(opts.json, "%v", err)
		cli.OsExit(2)
		return
	}
	for _, name := range opts.rules {
		if _, ok := contracts.LookupRule(name); !ok {
			failRun(opts.json, "unknown rule %q: run `gofastr verify --list` to see the catalog", name)
			cli.OsExit(2)
			return
		}
	}

	var notices []string
	note := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		notices = append(notices, msg)
		if !opts.json {
			cli.Info("%s", msg)
		}
	}
	noteWarn := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		notices = append(notices, msg)
		if !opts.json {
			cli.Warn("%s", msg)
		}
	}
	reportUnmounted(opts.root, reportProvenance(opts.root, note, noteWarn), note, noteWarn)

	var changedFiles map[string]bool
	if opts.changed {
		files, changedErr := contracts.ChangedFiles(opts.root, opts.changedRef)
		if changedErr != nil {
			failRun(opts.json, "%v", changedErr)
			cli.OsExit(2)
			return
		}
		if files == nil {
			noteWarn("--changed: %s is not a git repository: reporting everything", opts.root)
		} else {
			changedFiles = files
		}
	}

	var fixed []contracts.FixedDiagnostic
	if opts.fix {
		noteUnfixableRules(opts.rules, noteWarn, note)

		fixScope := report
		if len(opts.rules) > 0 {
			fixScope = fixScope.Only(opts.rules...)
		}
		applied, applyErr := fixScope.OnlyFiles(changedFiles).Apply()
		if applyErr != nil {
			if len(applied) > 0 {
				failRun(opts.json, "%v: %s", applyErr, partialWriteNote(applied))
			} else {
				failRun(opts.json, "%v", applyErr)
			}
			cli.OsExit(2)
			return
		}
		if len(applied) > 0 {
			for _, d := range applied {
				fixed = append(fixed, contracts.FixedDiagnostic{Rule: d.RuleID, File: d.File, Line: d.Line})
				if !opts.json {
					cli.Success("fixed %s at %s", d.RuleID, d.Location())
				}
			}
			pass, err = contracts.NewPass(opts.root, cfg)
			if err == nil {
				report, err = contracts.Run(pass, contracts.RunOptions{
					Capabilities: opts.capabilities,
					Analyzers:    opts.analyzers,
				})
			}
			if err != nil {
				failRun(opts.json, "re-verify after fixes: %v", err)
				cli.OsExit(2)
				return
			}
		} else if len(fixScope.Diagnostics) > 0 {
			switch {
			case changedFiles != nil && len(fixScope.Fixable()) > 0:
				n := len(fixScope.Fixable())
				note("nothing to fix in the changed files: %d fixable finding%s elsewhere; run without --changed to apply them.",
					n, map[bool]string{true: " sits", false: "s sit"}[n == 1])
			default:
				note("nothing to fix: nothing in scope carries a mechanical fix, baselined debt included; `gofastr verify --explain <rule>` writes out the fix to apply by hand.")
			}
		}
	}

	baselineFile := opts.baselinePath
	if baselineFile == "" {
		baselineFile = filepath.Join(opts.root, contracts.BaselineFileName)
	}
	if opts.baselineWrite {
		b := contracts.NewBaseline(report, time.Now(), "recorded by gofastr verify --baseline-write")
		if writeErr := contracts.WriteBaseline(baselineFile, b); writeErr != nil {
			failRun(opts.json, "%v", writeErr)
			cli.OsExit(2)
			return
		}
		if opts.json {
			if err := cli.EmitJSON(map[string]any{
				"baselineWritten": baselineFile,
				"accepted":        b.Total(),
				"notices":         notices,
			}); err != nil {
				cli.Fail("write JSON: %v", err)
				cli.OsExit(2)
			}
		} else {
			cli.Success("baseline written to %s: %d finding(s) accepted", baselineFile, b.Total())
			cli.Info("New findings will now fail; these will not. Re-record as you pay the debt down.")
		}
		return
	}
	applied, baselineErr := contractsrun.ReadAndApplyBaseline(report, baselineFile)
	if baselineErr != nil {
		failRun(opts.json, "%v", baselineErr)
		cli.OsExit(2)
		return
	}
	if !applied && opts.baselineSet {
		failRun(opts.json, "baseline %s does not exist: record one with `gofastr verify --baseline-write`", baselineFile)
		cli.OsExit(2)
		return
	}

	if changedFiles != nil {
		report.RestrictTo(changedFiles)
	}
	if len(opts.rules) > 0 {
		report = report.Only(opts.rules...)
	}

	report.Vet = vet
	report.Notices = notices
	report.Fixed = fixed

	if opts.sarifPath != "" {
		data, marshalErr := contracts.FormatSARIF(report, cli.Version)
		if marshalErr != nil {
			failRun(opts.json, "%v", marshalErr)
			cli.OsExit(2)
			return
		}
		if writeErr := os.WriteFile(opts.sarifPath, append(data, '\n'), 0o644); writeErr != nil {
			failRun(opts.json, "write %s: %v", opts.sarifPath, writeErr)
			cli.OsExit(2)
			return
		}
		if !opts.json {
			cli.Success("SARIF written to %s (%d result(s))", opts.sarifPath, len(report.Diagnostics))
		}
	}
	switch {
	case opts.json:
		data, marshalErr := contracts.FormatJSON(report)
		if marshalErr != nil {
			failRun(opts.json, "%v", marshalErr)
			cli.OsExit(2)
			return
		}
		emitVerifyJSON(data)
	case opts.sarifPath != "":
		if !report.Passed() {
			cli.Fail("%d error(s), %d warning(s): details in %s",
				report.Counts.Errors, report.Counts.Warnings, opts.sarifPath)
		}
	default:
		fmt.Print(contracts.FormatText(report, contracts.TextOptions{
			Color:   cli.StdoutIsTTY,
			Verbose: opts.verbose,
			Timings: opts.timings,
		}))
		printVerifyOutcome(report, opts.fix)
	}

	cli.OsExit(report.ExitCode())
}

func printVerifyOutcome(report *contracts.Report, fixed bool) {
	if report.Passed() {
		fmt.Println()
		cli.Success("Contracts verified.")
		return
	}
	fmt.Println()
	cli.Fail("%d error(s), %d warning(s): see above.", report.Counts.Errors, report.Counts.Warnings)
	if n := len(report.Fixable()); n > 0 && !fixed {
		cli.Info("%d finding(s) can be fixed mechanically: gofastr verify --fix", n)
	}
	if len(report.Diagnostics) > 0 {
		cli.Info("Explain any rule: gofastr verify --explain %s", report.Diagnostics[0].RuleID)
	}
}

func runGoVet(root string, capture bool) (out, suiteSkipped string, ok bool) {
	var buf strings.Builder
	transcript := func() string {
		//gofastr:allow(combinedparse) the vet transcript is the report shown to the user, and vet prints its diagnostics on stderr
		return strings.TrimSpace(buf.String())
	}
	run := func(args, env []string) bool {
		cmd := exec.Command("go", append(append([]string{"vet"}, args...), "./...")...)
		cmd.Dir = root
		cmd.Env = env
		if capture {
			cmd.Stdout, cmd.Stderr = &buf, &buf
		} else {
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		}
		return cmd.Run() == nil
	}
	if !run(nil, nil) {
		return transcript(), "", false
	}
	note := func(msg string) {
		out := io.Writer(os.Stderr)
		if capture {
			out = &buf
		}
		fmt.Fprintln(out, msg)
	}
	var suiteArgs, suiteEnv []string
	if isFrameworkTree(root) {
		tool, dir, buildErr := buildRepoVettool(root)
		if dir != "" {
			defer os.RemoveAll(dir)
		}
		if tool == "" {
			note("gofastr verify: ./cmd/vettool does not build, so the analyzer pass cannot run")
			if buildErr != nil {
				note(buildErr.Error())
			}
			return transcript(), "", false
		}
		suiteArgs = []string{"-vettool=" + tool}
	} else if suiteSkipped = suiteSkipReason(moduleGoVersion(root), cliGoVersion()); suiteSkipped != "" {
		note(suiteSkipped)
	} else if suiteArgs, suiteEnv = selfVettool(); suiteArgs == nil {
		note("gofastr verify: cannot find this binary's own path, so the analyzer pass cannot run")
		return transcript(), "", false
	}
	ok = true
	if suiteArgs != nil {
		ok = run(append(suiteArgs, "-hostport=false", "-waitgroup=false"), suiteEnv)
	}
	return transcript(), suiteSkipped, ok
}

var cliGoVersion = runtime.Version

func isFrameworkTree(root string) bool {
	body, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return false
	}
	return modfile.ModulePath(body) == project.GofastrModule
}

func moduleGoVersion(root string) string {
	cmd := exec.Command("go", "env", "GOVERSION")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func suiteSkipReason(moduleGo, builtWith string) string {
	if !goversion.IsValid(moduleGo) || !goversion.IsValid(builtWith) {
		return ""
	}
	if goversion.Compare(goversion.Lang(moduleGo), goversion.Lang(builtWith)) <= 0 {
		return ""
	}
	return fmt.Sprintf("gofastr verify: skipped the GoFastr analyzers: this module builds with %s and gofastr was built with %s; install a gofastr built with %s or later to run them", moduleGo, builtWith, goversion.Lang(moduleGo))
}

func buildRepoVettool(root string) (bin, dir string, err error) {
	if _, err := os.Stat(filepath.Join(root, "cmd", "vettool")); err != nil {
		return "", "", err
	}
	dir, err = os.MkdirTemp("", "gofastr-verify-vettool-")
	if err != nil {
		return "", "", err
	}
	bin = filepath.Join(dir, "vettool")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "./cmd/vettool")
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		return "", dir, fmt.Errorf("build repo vettool: %w\n%s", err, output)
	}
	return bin, dir, nil
}

func emitVetFailureJSON(root string, cfg *contracts.Config, vet *contracts.VetResult) {
	report := &contracts.Report{Root: root, ConfigPath: cfg.Path, FailOn: cfg.FailOn, Vet: vet}
	data, err := contracts.FormatJSON(report)
	if err != nil {
		failRun(true, "render JSON: %v", err)
		return
	}
	emitVerifyJSON(data)
}

func explainRule(idOrSlug string, asJSON bool) {
	rule, ok := contracts.LookupRule(idOrSlug)
	if !ok {
		message := fmt.Sprintf("unknown rule %q", idOrSlug)
		if near := contracts.SuggestRules(idOrSlug); len(near) > 0 {
			message += "; did you mean: " + strings.Join(near, ", ")
		}
		failRun(asJSON, "%s; run `gofastr verify --list` for the catalog", message)
		cli.OsExit(2)
		return
	}
	if asJSON {
		data, err := contracts.FormatCatalogJSON([]contracts.Rule{rule})
		if err != nil {
			failRun(asJSON, "%v", err)
			cli.OsExit(2)
			return
		}
		emitVerifyJSON(data)
		return
	}
	fmt.Print(contracts.FormatExplain(rule, cli.StdoutIsTTY))
}

func listRules(asJSON bool, capabilities []contracts.Capability) {
	rules := contracts.AllRules()
	if len(capabilities) > 0 {
		want := map[contracts.Capability]bool{}
		for _, c := range capabilities {
			want[c] = true
		}
		filtered := rules[:0]
		for _, r := range rules {
			if want[r.Capability] {
				filtered = append(filtered, r)
			}
		}
		rules = filtered
	}
	if asJSON {
		data, err := contracts.FormatCatalogJSON(rules)
		if err != nil {
			failRun(asJSON, "%v", err)
			cli.OsExit(2)
			return
		}
		emitVerifyJSON(data)
		return
	}
	fmt.Printf("\n%s: %d rules\n", cli.Bold("GoFastr contracts"), len(rules))
	current := contracts.Capability("")
	for _, r := range rules {
		if r.Capability != current {
			current = r.Capability
			cli.Printf("\n"+cli.Bold("%s")+"\n", current.Title())
		}
		cli.Printf("  %s  "+cli.Dim("%-8s")+" %-34s %s\n",
			r.ID, r.Severity.String(), r.Slug, r.Title)
	}
	fmt.Printf("\n%s\n", cli.Dim("gofastr verify --explain <id>   full description, why it matters, and the fix"))
}

type verifyOptions struct {
	root          string
	configPath    string
	capabilities  []contracts.Capability
	analyzers     []string
	rules         []string
	explain       string
	sarifPath     string
	baselinePath  string
	baselineSet   bool
	baselineWrite bool
	changedRef    string
	changed       bool
	json          bool
	list          bool
	fix           bool
	strict        bool
	verbose       bool
	timings       bool
	noVet         bool
	help          bool
}

func parseVerifyArgs(args []string) (verifyOptions, error) {
	opts := verifyOptions{root: "."}
	sawRoot := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		for _, valued := range []string{"--config", "--explain", "--sarif", "--analyzer", "--rule", "--root", "--baseline"} {
			if arg != valued {
				continue
			}
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return opts, fmt.Errorf("%s needs a value (`%s <value>` or `%s=<value>`)", valued, valued, valued)
			}
			arg = valued + "=" + args[i+1]
			i++
			break
		}
		switch {
		case arg == "--help" || arg == "-h":
			opts.help = true
		case arg == "--json":
			opts.json = true
		case arg == "--list":
			opts.list = true
		case arg == "--fix":
			opts.fix = true
		case arg == "--strict":
			opts.strict = true
		case arg == "--verbose" || arg == "-v":
			opts.verbose = true
		case arg == "--timings":
			opts.timings = true
		case arg == "--no-vet":
			opts.noVet = true
		case strings.HasPrefix(arg, "--config="):
			opts.configPath = strings.TrimPrefix(arg, "--config=")
		case strings.HasPrefix(arg, "--explain="):
			opts.explain = strings.TrimPrefix(arg, "--explain=")
		case strings.HasPrefix(arg, "--sarif="):
			opts.sarifPath = strings.TrimPrefix(arg, "--sarif=")
		case arg == "--baseline-write":
			opts.baselineWrite = true
		case arg == "--changed":
			opts.changed = true
		case strings.HasPrefix(arg, "--changed="):
			opts.changed = true
			opts.changedRef = strings.TrimPrefix(arg, "--changed=")
		case strings.HasPrefix(arg, "--baseline="):
			opts.baselinePath = strings.TrimPrefix(arg, "--baseline=")
			opts.baselineSet = true
		case strings.HasPrefix(arg, "--root="):
			opts.root = strings.TrimPrefix(arg, "--root=")
			sawRoot = true
		case strings.HasPrefix(arg, "--rule="):
			for _, name := range strings.Split(strings.TrimPrefix(arg, "--rule="), ",") {
				if name = strings.TrimSpace(name); name != "" {
					opts.rules = append(opts.rules, name)
				}
			}
		case strings.HasPrefix(arg, "--analyzer="):
			for _, name := range strings.Split(strings.TrimPrefix(arg, "--analyzer="), ",") {
				if name = strings.TrimSpace(name); name != "" {
					opts.analyzers = append(opts.analyzers, name)
				}
			}
		case strings.HasPrefix(arg, "-"):
			return opts, fmt.Errorf("unknown flag %s: run `gofastr verify --help`", arg)
		default:
			capability, capErr := contracts.ParseCapability(arg)
			if capErr == nil {
				opts.capabilities = append(opts.capabilities, capability)
				continue
			}
			if sawRoot {
				return opts, capErr
			}
			if info, statErr := os.Stat(arg); statErr == nil && info.IsDir() {
				opts.root, sawRoot = arg, true
				continue
			}
			return opts, capErr
		}
	}
	return opts, nil
}

func printVerifyUsage() {
	fmt.Printf(`
%s: check the app against the GoFastr contract

%s:
  gofastr verify [capability...] [flags]

Runs go vet and GoFastr's type-aware analyzers, then every contract
analyzer, and reports what does not hold.
Strict by default: every rule in the catalog is enforced at its declared
severity unless a gofastr.settings.yml relaxes it, or a
%s directive on the line waives one instance.

%s:
  meta  routing  permissions  security  data  entities
  architecture  rendering  accessibility  performance  testing  ai

%s:
  --list             Print the rule catalog and exit
  --explain <rule>   Print one rule in full: why it matters and how to fix it
  --json             Machine-readable report (every diagnostic carries its rule)
  --sarif <file>     Write SARIF 2.1.0 for code scanning / IDE integration
  --fix              Apply the mechanical fixes, then re-verify
  --baseline-write   Write current gating findings as accepted debt to the
                     baseline file. Commit the file to share it with the team.
  --baseline <file>  Use a baseline other than .gofastr-contracts-baseline.json
  --changed[=<ref>]  Report only findings in files this change touched.
                     Bare form = uncommitted work; with a ref = everything
                     since the fork point with it (e.g. --changed=main).
                     The analysis still runs whole-tree, so cross-file
                     findings are still found; only reporting narrows.
  --strict           Warnings fail the run too
  --config <file>    Settings file whose contracts: section applies
                     (default: gofastr.settings.yml at the project root)
  --analyzer <name>  Run only the named analyzer(s), comma-separated
  --rule <id>        Report only the named rule(s), comma-separated. IDs or
                     slugs. Pair with --fix to apply one rule's fixes at a
                     time, so the edits stay reviewable.
  --root <dir>       Project root (default: .)
  --no-vet           Skip the vet stage (go vet and the GoFastr analyzers)
  --timings          Show per-analyzer wall time
  --verbose, -v      Show the full explanation under every finding
  --help             This message

%s:
  gofastr verify
  gofastr verify security permissions
  gofastr verify --explain GOFASTR1002
  gofastr verify --json | jq '.diagnostics[] | select(.severity=="error")'
  gofastr verify --sarif verify.sarif

%s: 0 clean · 1 findings at or above the fail-on severity · 2 bad usage
`,
		cli.Bold("gofastr verify"), cli.Bold("Usage"), cli.Bold("//gofastr:allow(RULE)"),
		cli.Bold("Capabilities"), cli.Bold("Flags"), cli.Bold("Examples"), cli.Bold("Exit codes"))
}

func failRun(jsonMode bool, format string, args ...any) {
	if jsonMode {
		defer cli.BeginJSON()()
		if err := cli.EmitJSON(map[string]string{"error": fmt.Sprintf(format, args...)}); err != nil {
			cli.Fail("write JSON: %v", err)
		}
	}
	cli.Fail(format, args...)
}

func emitVerifyJSON(data []byte) {
	defer cli.BeginJSON()()
	if err := cli.EmitRawJSON(data); err != nil {
		cli.Fail("write JSON: %v", err)
		cli.OsExit(2)
	}
}

func partialWriteNote(applied []contracts.Diagnostic) string {
	files := map[string]bool{}
	for _, d := range applied {
		files[d.File] = true
	}
	n := len(applied)
	return fmt.Sprintf("%d fix%s already written to %s; the tree has changed, re-run verify",
		n, map[bool]string{true: " was", false: "es were"}[n == 1],
		strings.Join(contracts.SortedFiles(files), ", "))
}

func noteUnfixableRules(names []string, noteWarn, note func(string, ...any)) {
	for _, name := range names {
		rule, ok := contracts.LookupRule(name)
		if !ok || rule.Autofix {
			continue
		}
		noteWarn("%s (%s) has no autofix: it has to be applied by hand.", rule.ID, rule.Slug)
		note("why: gofastr verify --explain %s", rule.ID)
	}
}
