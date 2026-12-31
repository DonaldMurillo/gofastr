package verifycmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	goversion "go/version"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/seoaudit"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
	"github.com/DonaldMurillo/gofastr/internal/codeaudit"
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
	if handled := runVerifyQuery(opts); handled {
		return
	}
	code, err := (&verifyRun{opts: opts}).run()
	if err != nil {
		failRun(opts.json, "%v", err)
		code = 2
	}
	cli.OsExit(code)
}

func runVerifyQuery(opts verifyOptions) bool {
	if opts.help {
		printVerifyUsage()
		return true
	}
	if opts.pkg != nil && (opts.list || opts.deferred || opts.explain != "") {
		failRun(opts.json, "--pkg requires full verification")
		cli.OsExit(2)
		return true
	}
	if opts.deferred {
		runDeferredList(opts)
		return true
	}
	if opts.explain != "" {
		if opts.hasSuppressFlags() || opts.hasQualityFlags() {
			failRun(opts.json, "--explain cannot be combined with --suppress or quality override flags")
			cli.OsExit(2)
			return true
		}
		explainRule(opts.explain, opts.json)
		return true
	}
	if opts.list {
		if opts.hasSuppressFlags() || opts.hasQualityFlags() {
			failRun(opts.json, "--list cannot be combined with --suppress or quality override flags")
			cli.OsExit(2)
			return true
		}
		listRules(opts.json, opts.capabilities)
		return true
	}
	return false
}

func runDeferredList(opts verifyOptions) {
	if opts.list || opts.explain != "" || opts.fix || opts.audit || opts.report || opts.baselineWrite || opts.baselineSet || opts.hasSuppressFlags() || opts.hasQualityFlags() || opts.changed || opts.sarifPath != "" || len(opts.rules)+len(opts.capabilities)+len(opts.analyzers) > 0 {
		failRun(opts.json, "--deferred lists the whole project's deferred requirements and cannot be combined with other actions or filters")
		cli.OsExit(2)
		return
	}
	if err := listDeferred(opts.root, opts.configPath, opts.json, true); err != nil {
		failRun(opts.json, "%v", err)
		cli.OsExit(2)
	}
}

// verifyRun is one run over a tree: each step reads what the one before left.
type verifyRun struct {
	fullApp   bool
	opts      verifyOptions
	cfg       *contracts.Config
	pass      *contracts.Pass
	vet       *contracts.VetResult
	report    *contracts.Report
	codeAudit *codeaudit.CodeGraph
	waivers   []contracts.Waiver
	// changed is nil when the report covers every file.
	changed map[string]bool
	notices []string
	fixed   []contracts.FixedDiagnostic
}

func (v *verifyRun) checkApp() bool {
	v.fullApp = v.pass.SEOPackage != "" || v.opts.fullApp(v.pass)
	if !v.fullApp {
		return true
	}
	if err := verifyApp(v.pass, v.opts.json); err != nil {
		if v.opts.json {
			v.failedReport(err.Error())
		} else {
			cli.Fail("%v", err)
		}
		return false
	}
	return true
}

// run returns the exit code, or the error that stopped the run.
func (v *verifyRun) run() (int, error) {
	if err := v.opts.conflict(); err != nil {
		return 0, err
	}
	if err := v.load(); err != nil {
		return 0, err
	}
	if !v.runVet() || !v.checkApp() {
		return 1, nil
	}
	if err := v.analyze(); err != nil {
		return 0, err
	}
	reportUnmounted(v.opts.root, reportProvenance(v.opts.root, v.note, v.noteWarn), v.note, v.noteWarn)
	if err := v.readChanged(); err != nil {
		return 0, err
	}
	if ok, err := v.fix(); !ok {
		return 1, err
	}
	if v.opts.baselineWrite {
		return v.writeBaseline()
	}
	if err := v.applyBaseline(); err != nil {
		return 0, err
	}
	v.narrow()
	if v.opts.suppress {
		return v.writeSuppressions()
	}
	if v.opts.audit {
		if err := v.runCodeAudit(); err != nil {
			return 0, fmt.Errorf("--audit: %w", err)
		}
	}
	v.report.Notices = v.notices
	return v.print()
}

func (v *verifyRun) runCodeAudit() error {
	cfg, err := v.buildCodeAuditConfig()
	if err != nil {
		return err
	}
	g, err := codeaudit.Run(context.Background(), cfg)
	if err != nil {
		return err
	}
	v.narrowCodeAudit(g)
	v.codeAudit = g
	return nil
}

// auditBlocks reports whether --audit found a blocking error. The audit has
// rules the contract run does not, so this can be true when every contract holds.
func (v *verifyRun) auditBlocks() bool {
	return v.codeAudit != nil && v.codeAudit.HasBlockingFailures()
}

func (v *verifyRun) buildCodeAuditConfig() (codeaudit.RunConfig, error) {
	cfg := codeaudit.RunConfig{
		Root:            v.opts.root,
		ContractsConfig: v.cfg,
		Analyzers:       v.opts.analyzers,
		BaselinePath:    v.baselineFile(),
		NeuralAuditor:   auditgguf.ResolveCodeAuditor(""),
	}
	if v.opts.configPath == "" {
		return cfg, nil
	}
	auditCfg, err := loadSelectedCodeAuditConfig(v.cfg.Path)
	if err != nil {
		return cfg, err
	}
	cfg.AuditConfig = auditCfg
	return cfg, nil
}

func loadSelectedCodeAuditConfig(path string) (*codeaudit.CodeAuditConfig, error) {
	if path == "" {
		return &codeaudit.CodeAuditConfig{}, nil
	}
	f, err := settings.Load(path)
	if err != nil {
		return nil, err
	}
	if f.Section("code_audit") == nil {
		return &codeaudit.CodeAuditConfig{}, nil
	}
	return codeaudit.LoadConfigFile(path)
}

func (v *verifyRun) narrowCodeAudit(g *codeaudit.CodeGraph) {
	if v.changed == nil && len(v.opts.rules) == 0 && len(v.opts.capabilities) == 0 && v.opts.configPath == "" {
		return
	}
	g.VerifyFindings = v.filterCodeFindings(g.VerifyFindings)
	g.AuditFindings = v.filterCodeFindings(g.AuditFindings)
	g.Escalations = v.filterCodeEscalations(g.Escalations)
	g.HygieneScore, g.RecipeScore = codeaudit.ComputeScores(g)
}

func (v *verifyRun) filterCodeFindings(in []codeaudit.CodeFinding) []codeaudit.CodeFinding {
	out := make([]codeaudit.CodeFinding, 0, len(in))
	for _, f := range in {
		if v.matchesCodeFinding(f) {
			out = append(out, f)
		}
	}
	return out
}

func (v *verifyRun) matchesCodeFinding(f codeaudit.CodeFinding) bool {
	if v.changed != nil && !v.changed[f.File] && !v.changed[filepath.ToSlash(f.File)] {
		return false
	}
	if len(v.opts.rules) > 0 && !v.opts.wantsRule(f.RuleID) {
		return false
	}
	rule, ok := contracts.LookupRule(f.RuleID)
	if ok && v.opts.configPath != "" && (!v.cfg.Enabled(rule) || v.cfg.ExemptFor(rule, f.File)) {
		return false
	}
	if len(v.opts.capabilities) > 0 && (!ok || !slices.Contains(v.opts.capabilities, rule.Capability)) {
		return false
	}
	return true
}

func (v *verifyRun) filterCodeEscalations(in []codeaudit.CodeEscalation) []codeaudit.CodeEscalation {
	if len(v.opts.rules) > 0 || len(v.opts.capabilities) > 0 {
		return nil
	}
	if v.changed == nil {
		return in
	}
	out := make([]codeaudit.CodeEscalation, 0, len(in))
	for _, e := range in {
		if v.changed[e.File] || v.changed[filepath.ToSlash(e.File)] {
			out = append(out, e)
		}
	}
	return out
}

func (o verifyOptions) conflict() error {
	if err := o.suppressConflict(); err != nil {
		return err
	}
	if !o.baselineWrite {
		return nil
	}
	switch {
	case o.sarifPath != "":
		return errors.New("--baseline-write and --sarif cannot be combined; record the baseline and export SARIF in separate runs")
	case o.report:
		return errors.New("--baseline-write and --report cannot be combined; record the baseline and read the report in separate runs")
	case o.audit:
		return errors.New("--baseline-write and --audit cannot be combined; record the baseline and run the code audit in separate runs")
	case len(o.rules) > 0 || len(o.capabilities) > 0 || len(o.analyzers) > 0 || o.noComplexity || o.noDupl || o.maxComplexity != "" || o.duplTokens != "":
		return errors.New("--baseline-write records the whole tree's accepted debt; combined with --rule, a capability filter, or complexity/duplication overrides it would alter or erase other rules' entries. Run it without filters")
	}
	return nil
}

func (o verifyOptions) hasSuppressFlags() bool {
	return o.suppress || o.reasonSet || o.fileSet || o.funcSet || o.matchSet
}

func (o verifyOptions) hasQualityFlags() bool {
	return o.noComplexity || o.noDupl || o.maxComplexity != "" || o.duplTokens != "" || o.allowCommands
}

func (o verifyOptions) suppressConflict() error {
	hasSubFlag := o.reasonSet || o.fileSet || o.funcSet || o.matchSet
	if !o.suppress {
		if hasSubFlag {
			return errors.New("--reason, --file, --function, and --match require --suppress")
		}
		return nil
	}
	switch {
	case strings.TrimSpace(o.reason) == "":
		return errors.New("--suppress requires --reason <why>")
	case o.baselineWrite:
		return errors.New("--suppress and --baseline-write cannot be combined")
	case o.fix:
		return errors.New("--suppress and --fix cannot be combined")
	case o.sarifPath != "":
		return errors.New("--suppress and --sarif cannot be combined")
	case o.report:
		return errors.New("--suppress and --report cannot be combined")
	case o.audit:
		return errors.New("--suppress and --audit cannot be combined")
	}
	return nil
}

func (v *verifyRun) note(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	v.notices = append(v.notices, msg)
	if !v.opts.json {
		cli.Info("%s", msg)
	}
}

func (v *verifyRun) noteWarn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	v.notices = append(v.notices, msg)
	if !v.opts.json {
		cli.Warn("%s", msg)
	}
}

func (v *verifyRun) load() (err error) {
	if v.cfg, err = contracts.LoadConfig(v.opts.root, v.opts.configPath); err != nil {
		return err
	}
	if err := v.applyQualityFlags(); err != nil {
		return err
	}
	if v.opts.strict {
		v.cfg.FailOn = contracts.SeverityWarn
	}
	v.pass, err = contracts.NewPass(v.opts.root, v.cfg)
	if err != nil || v.opts.pkg == nil {
		return err
	}
	return v.selectPackage(*v.opts.pkg)
}

func (v *verifyRun) applyQualityFlags() error {
	if v.opts.maxComplexity != "" {
		n, err := parseNonNegFlag("--max-complexity", v.opts.maxComplexity)
		if err != nil {
			return err
		}
		v.cfg.Complexity.Max = n
	}
	if v.opts.duplTokens != "" {
		n, err := parseNonNegFlag("--dupl-tokens", v.opts.duplTokens)
		if err != nil {
			return err
		}
		v.cfg.Duplication.Tokens = n
	}
	if v.opts.noComplexity {
		v.cfg.Complexity.Max = 0
	}
	if v.opts.noDupl {
		v.cfg.Duplication.Tokens = 0
	}
	v.cfg.AllowCommands = v.cfg.AllowCommands || v.opts.allowCommands
	v.cfg.CommandFlags = []string{"--allow-commands", "--config " + cli.ShellWord(v.cfg.Path)}
	return nil
}

func (v *verifyRun) runVet() (passed bool) {
	v.vet = &contracts.VetResult{}
	if v.opts.noVet {
		v.vet.Skipped = "--no-vet"
		return true
	}
	if !v.opts.json {
		cli.Info("Running go vet...")
	}
	v.vet.Ran = true
	var out string
	out, v.vet.SuiteSkipped, v.vet.Passed = runGoVet(v.opts.root, v.opts.json)
	switch {
	case !v.vet.Passed:
		v.vetFailed(out)
	case !v.opts.json:
		cli.Success("go vet passed")
	}
	return v.vet.Passed
}

func (v *verifyRun) vetFailed(out string) {
	if len(v.fixed) > 0 {
		v.noteWarn("go vet passed before the fixes and fails after them: %s", partialWriteNote(v.fixed))
	}
	if !v.opts.json {
		cli.Fail("go vet found issues: fix those first")
		return
	}
	v.vet.Output = out
	v.failedReport()
}

func (v *verifyRun) failedReport(problems ...string) {
	data, err := contracts.FormatJSON(&contracts.Report{Errors: problems,
		Root: v.pass.Root, ConfigPath: v.cfg.Path, FailOn: v.cfg.FailOn,
		Vet: v.vet, Notices: v.notices, Fixed: v.fixed,
	})
	if err != nil {
		failRun(true, "render JSON: %v", err)
		return
	}
	emitVerifyJSON(data)
}

func (o verifyOptions) requiresSEO() bool {
	for _, id := range o.rules {
		if rule, ok := contracts.LookupRule(id); ok && (rule.Capability == contracts.CapSEO || rule.ID == contracts.RuleAxeViolation) {
			return true
		}
	}
	return slices.Contains(o.capabilities, contracts.CapSEO) || slices.Contains(o.analyzers, "seo")
}

func (v *verifyRun) analyze() (err error) {
	seo := v.opts.requiresSEO()
	if !v.fullApp && (seo || len(v.opts.capabilities)+len(v.opts.analyzers) == 0) {
		v.pass.RequireSEO = seo
		if err := seoaudit.Refresh(v.pass); err != nil {
			return fmt.Errorf("SEO audit: %w", err)
		}
	}
	v.report, err = contracts.Run(v.pass, contracts.RunOptions{
		Capabilities: v.opts.capabilities,
		Analyzers:    v.opts.analyzers,
	})
	if err != nil {
		return err
	}
	for _, name := range v.opts.rules {
		if _, ok := contracts.LookupRule(name); !ok {
			return fmt.Errorf("unknown rule %q: run `gofastr verify --list` to see the catalog", name)
		}
	}
	return nil
}

func (v *verifyRun) readChanged() error {
	if !v.opts.changed {
		return nil
	}
	files, err := contracts.ChangedFiles(v.opts.root, v.opts.changedRef)
	if err != nil {
		return err
	}
	if files == nil {
		v.noteWarn("--changed: %s is not a git repository: reporting everything", v.opts.root)
	}
	v.changed = files
	return nil
}

func (v *verifyRun) fix() (ok bool, err error) {
	if !v.opts.fix {
		return true, nil
	}
	noteUnfixableRules(v.opts.rules, v.noteWarn, v.note)

	scope := v.report
	if len(v.opts.rules) > 0 {
		scope = scope.Only(v.opts.rules...)
	}
	applied, err := scope.OnlyFiles(v.changed).Apply()
	for _, d := range applied {
		v.fixed = append(v.fixed, contracts.FixedDiagnostic{Rule: d.RuleID, File: d.File, Line: d.Line})
	}
	switch {
	case err != nil && len(applied) > 0:
		return false, fmt.Errorf("%w: %s", err, partialWriteNote(v.fixed))
	case err != nil:
		return false, err
	case len(applied) == 0:
		v.noteNothingFixed(scope)
		return true, nil
	}
	if !v.opts.json {
		for _, d := range applied {
			cli.Success("fixed %s at %s", d.RuleID, d.Location())
		}
	}
	return v.verifyFixed()
}

func (v *verifyRun) verifyFixed() (ok bool, err error) {
	if !v.runVet() {
		return false, nil
	}
	if v.pass, err = contracts.NewPass(v.opts.root, v.cfg); err == nil {
		err = v.analyze()
	}
	if err != nil {
		return false, fmt.Errorf("re-verify after fixes: %w", err)
	}
	return true, nil
}

func (v *verifyRun) noteNothingFixed(scope *contracts.Report) {
	if len(scope.Diagnostics) == 0 {
		return
	}
	if n := len(scope.Fixable()); v.changed != nil && n > 0 {
		v.note("nothing to fix in the changed files: %d fixable finding%s elsewhere; run without --changed to apply them.",
			n, map[bool]string{true: " sits", false: "s sit"}[n == 1])
		return
	}
	v.note("nothing to fix: nothing in scope carries a mechanical fix, baselined debt included; `gofastr verify --explain <rule>` writes out the fix to apply by hand.")
}

func (v *verifyRun) baselineFile() string {
	if v.opts.baselinePath != "" {
		return v.opts.baselinePath
	}
	return filepath.Join(v.opts.root, contracts.BaselineFileName)
}

func (v *verifyRun) writeBaseline() (int, error) {
	file := v.baselineFile()
	b := contracts.NewBaseline(v.report, time.Now(), "recorded by gofastr verify --baseline-write")
	if err := contracts.WriteBaseline(file, b); err != nil {
		return 0, err
	}
	if !v.opts.json {
		cli.Success("baseline written to %s: %d finding(s) accepted", file, b.Total())
		cli.Info("New findings will now fail; these will not. Re-record as you pay the debt down.")
		return 0, nil
	}
	if err := cli.EmitJSON(map[string]any{
		"baselineWritten": file,
		"accepted":        b.Total(),
		"notices":         v.notices,
	}); err != nil {
		cli.Fail("write JSON: %v", err)
		return 2, nil
	}
	return 0, nil
}

func (v *verifyRun) applyBaseline() error {
	file := v.baselineFile()
	applied, err := contractsrun.ReadAndApplyBaseline(v.report, file)
	if err != nil {
		return err
	}
	if !applied && v.opts.baselineSet {
		return fmt.Errorf("baseline %s does not exist: record one with `gofastr verify --baseline-write`", file)
	}
	return nil
}

func (v *verifyRun) narrow() {
	v.waivers = slices.Clone(v.report.Waivers)
	if v.changed != nil {
		v.report.RestrictTo(v.changed)
		v.waivers = slices.DeleteFunc(v.waivers, func(w contracts.Waiver) bool { return !v.changed[w.File] })
	}
	if len(v.opts.rules) > 0 {
		v.report = v.report.Only(v.opts.rules...)
		v.waivers = slices.DeleteFunc(v.waivers, func(w contracts.Waiver) bool { return !v.opts.wantsRule(w.Rule) })
	}
	v.report.Vet = v.vet
	v.report.Notices = v.notices
	v.report.Fixed = v.fixed
}

func (o verifyOptions) wantsRule(id string) bool {
	return slices.ContainsFunc(o.rules, func(name string) bool {
		rule, _ := contracts.LookupRule(name)
		return rule.ID == id
	})
}

func (v *verifyRun) print() (int, error) {
	if v.opts.sarifPath != "" {
		if err := v.writeSARIF(); err != nil {
			return 0, err
		}
	}
	switch {
	case v.opts.json:
		if err := v.printJSON(); err != nil {
			return 0, err
		}
	case v.opts.report:
		printReport(newChoiceReport(v.pass, v.report, v.waivers), v.report, v.opts.verbose)
		v.printVerdict()
	case v.opts.sarifPath != "":
		if !v.report.Passed() {
			cli.Fail("%d error(s), %d warning(s): details in %s",
				v.report.Counts.Errors, v.report.Counts.Warnings, v.opts.sarifPath)
		}
	default:
		fmt.Print(contracts.FormatText(v.report, contracts.TextOptions{
			Color:   cli.StdoutIsTTY,
			Verbose: v.opts.verbose,
			Timings: v.opts.timings,
		}))
		v.printVerifyOutcome()
	}
	if !v.opts.json && v.codeAudit != nil {
		fmt.Println()
		cli.Print(codeaudit.FormatReport(v.codeAudit))
	}
	if v.auditBlocks() {
		return 1, nil
	}
	return v.report.ExitCode(), nil
}

func (v *verifyRun) writeSARIF() error {
	data, err := contracts.FormatSARIF(v.report, cli.Version)
	if err != nil {
		return err
	}
	if err := os.WriteFile(v.opts.sarifPath, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", v.opts.sarifPath, err)
	}
	if !v.opts.json {
		cli.Success("SARIF written to %s (%d result(s))", v.opts.sarifPath, len(v.report.Diagnostics))
	}
	return nil
}

func (v *verifyRun) printJSON() error {
	data, err := contracts.FormatJSON(v.report)
	if err == nil && v.opts.report {
		data, err = withReport(data, newChoiceReport(v.pass, v.report, v.waivers))
	}
	if err == nil && v.codeAudit != nil {
		data, err = withJSONField(data, "code_audit", v.codeAudit)
		if v.auditBlocks() {
			data = bytes.Replace(data, []byte("\n  \"passed\": true"), []byte("\n  \"passed\": false"), 1)
		}
	}
	if err != nil {
		return err
	}
	emitVerifyJSON(data)
	return nil
}

func (v *verifyRun) printVerdict() {
	if v.report.Passed() {
		v.printPassed()
		return
	}
	cli.Fail("%d error(s), %d warning(s).", v.report.Counts.Errors, v.report.Counts.Warnings)
}

func (v *verifyRun) printPassed() {
	if v.auditBlocks() {
		cli.Fail("The code audit found blocking errors: see below.")
		return
	}
	cli.Success("Contracts verified.")
}

func (v *verifyRun) printVerifyOutcome() {
	report := v.report
	fmt.Println()
	if report.Passed() {
		v.printPassed()
		return
	}
	cli.Fail("%d error(s), %d warning(s): see above.", report.Counts.Errors, report.Counts.Warnings)
	if n := len(report.Fixable()); n > 0 && !v.opts.fix {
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
	pkg           *string
	rootSet       bool
	configPath    string
	capabilities  []contracts.Capability
	analyzers     []string
	rules         []string
	explain       string
	sarifPath     string
	baselinePath  string
	baselineSet   bool
	baselineWrite bool
	deferred      bool
	changedRef    string
	changed       bool
	json          bool
	list          bool
	fix           bool
	strict        bool
	verbose       bool
	timings       bool
	noVet         bool
	noComplexity  bool
	noDupl        bool
	allowCommands bool
	maxComplexity string
	duplTokens    string
	suppress      bool
	reason        string
	reasonSet     bool
	files         []string
	fileSet       bool
	functions     []string
	funcSet       bool
	match         string
	matchSet      bool
	report        bool
	audit         bool
	help          bool
}

func parseVerifyArgs(args []string) (verifyOptions, error) {
	opts := verifyOptions{root: "."}
	switches, valued := opts.switches(), opts.valued()
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if on, ok := switches[arg]; ok {
			*on = true
			continue
		}
		flag, value, hasValue := strings.Cut(arg, "=")
		if set, ok := valued[flag]; ok {
			if !hasValue {
				i++
				if i >= len(args) || strings.HasPrefix(args[i], "-") {
					return opts, fmt.Errorf("%s needs a value (`%s <value>` or `%s=<value>`)", flag, flag, flag)
				}
				value = args[i]
			}
			set(value)
			continue
		}
		if err := opts.word(arg); err != nil {
			return opts, err
		}
	}
	return opts, nil
}

func parseNonNegFlag(flag, raw string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s expects a non-negative integer, got %q", flag, raw)
	}
	return n, nil
}

func (o *verifyOptions) switches() map[string]*bool {
	return map[string]*bool{
		"--help": &o.help, "-h": &o.help, "--json": &o.json, "--list": &o.list, "--deferred": &o.deferred, "--fix": &o.fix,
		"--strict": &o.strict, "--verbose": &o.verbose, "-v": &o.verbose, "--timings": &o.timings,
		"--no-vet": &o.noVet, "--no-complexity": &o.noComplexity, "--no-dupl": &o.noDupl,
		"--allow-commands": &o.allowCommands, "--suppress": &o.suppress,
		"--baseline-write": &o.baselineWrite, "--changed": &o.changed,
		"--report": &o.report, "--audit": &o.audit,
	}
}

func (o *verifyOptions) valued() map[string]func(string) {
	return map[string]func(string){
		"--config":         func(v string) { o.configPath = v },
		"--explain":        func(v string) { o.explain = v },
		"--sarif":          func(v string) { o.sarifPath = v },
		"--changed":        func(v string) { o.changed, o.changedRef = true, v },
		"--baseline":       func(v string) { o.baselinePath, o.baselineSet = v, true },
		"--pkg":            func(v string) { o.pkg = &v },
		"--root":           func(v string) { o.root, o.rootSet = v, true },
		"--rule":           func(v string) { o.rules = append(o.rules, listedNames(v)...) },
		"--analyzer":       func(v string) { o.analyzers = append(o.analyzers, listedNames(v)...) },
		"--max-complexity": func(v string) { o.maxComplexity = v },
		"--dupl-tokens":    func(v string) { o.duplTokens = v },
		"--reason":         func(v string) { o.reason, o.reasonSet = v, true },
		"--file":           func(v string) { o.files, o.fileSet = append(o.files, listedNames(v)...), true },
		"--function":       func(v string) { o.functions, o.funcSet = append(o.functions, listedFuncNames(v)...), true },
		"--match":          func(v string) { o.match, o.matchSet = v, true },
	}
}

func listedNames(list string) []string {
	var out []string
	for name := range strings.SplitSeq(list, ",") {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// listedFuncNames splits comma-separated function names without splitting on
// commas inside generic type parameter lists like `(*Map[K,V]).Get`.
func listedFuncNames(list string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(list); i++ {
		switch list[i] {
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				if item := strings.TrimSpace(list[start:i]); item != "" {
					out = append(out, item)
				}
				start = i + 1
			}
		}
	}
	if item := strings.TrimSpace(list[start:]); item != "" {
		out = append(out, item)
	}
	return out
}

// word takes an argument that is no known flag: a capability, or the root.
func (o *verifyOptions) word(arg string) error {
	if strings.HasPrefix(arg, "-") {
		return fmt.Errorf("unknown flag %s: run `gofastr verify --help`", arg)
	}
	capability, err := contracts.ParseCapability(arg)
	if err == nil {
		o.capabilities = append(o.capabilities, capability)
		return nil
	}
	if info, statErr := os.Stat(arg); o.rootSet || statErr != nil || !info.IsDir() {
		return err
	}
	o.root, o.rootSet = arg, true
	return nil
}

func printVerifyUsage() {
	fmt.Printf(`
%s: check the app against the GoFastr contract

%s:
  gofastr verify [capability...] [flags]

Runs vet and contract checks. In an app directory, a full run also runs
go test ./... and checks public screens in Chrome. It builds a fresh preview
unless GOFASTR_SEO_URL selects a server. Only verify trusted apps.
Strict by default: every rule in the catalog is enforced at its declared
severity unless a gofastr.settings.yml relaxes it, or a
%s directive on the line waives one instance.

%s:
  meta  routing  permissions  security  data  entities
  architecture  rendering  accessibility  performance  testing  seo  ai  quality

Set GOFASTR_SEO_URL to select an existing server. Filtered runs and
--no-vet use existing coverage unless a URL is supplied.

%s:
  --pkg <pkg>        Preview this main package while verifying the whole project
  --list             Print the rule catalog and exit
  --deferred         List production obligations and exit (inspection only)
  --explain <rule>   Print one rule in full: why it matters and how to fix it
  --json             Machine-readable report (every diagnostic carries its rule)
  --report           Show what the project uses, ask why about each part it writes
                     by hand or protection it turned off, and print the reasons
                     already in the code. Exit codes stay the same; with --json
                     it adds a "report" field.
  --audit            Also run the optional GoFastr code/recipe/hygiene audit
                     (same engine as 'gofastr audit code'). A blocking audit
                     finding exits 1 and a bad code_audit section exits 2;
                     advisory notes do not. With --json it adds "code_audit".
  --sarif <file>     Write SARIF 2.1.0 for code scanning / IDE integration
  --fix              Apply the mechanical fixes, then re-verify
  --baseline-write   Write current gating findings as accepted debt to the
                     baseline file. Commit the file to share it with the team.
  --baseline <file>  Use a baseline other than .gofastr-contracts-baseline.json
  --suppress         Record matched findings under contracts.allow in
                     gofastr.settings.yml (requires --reason). Pair with --rule,
                     --file, --function, --match, or --changed to narrow targets.
  --reason <text>    Why the suppressed finding(s) are accepted (used with --suppress)
  --file <glob>      Narrow --suppress to findings in matching file(s), comma-separated
  --function <name>  Narrow --suppress to findings in matching Go function(s)
  --match <text>     Narrow --suppress to findings whose message contains <text>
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
  --no-complexity    Skip cognitive complexity checks (GOFASTR2201) for this run
  --no-dupl          Skip duplicate-code checks (GOFASTR2202) for this run
  --max-complexity <n>
                     Override the cognitive complexity limit for this run (0 disables)
  --dupl-tokens <n>  Override the duplicate-code AST token threshold (0 disables)
  --allow-commands   Allow external analyzer commands from a discovered settings file
  --timings          Show per-analyzer wall time
  --verbose, -v      Show the full explanation under every finding; with
                     --report, every place and not the first five
  --help             This message

%s:
  gofastr verify
  gofastr verify security permissions
  gofastr verify --explain GOFASTR1002
  gofastr verify --json | jq '.diagnostics[] | select(.severity=="error")'
  gofastr verify --sarif verify.sarif
  gofastr verify --report --no-vet
  gofastr verify --suppress --rule GOFASTR2201 --file parse.go --reason "parser mirrors grammar"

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

func partialWriteNote(applied []contracts.FixedDiagnostic) string {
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
