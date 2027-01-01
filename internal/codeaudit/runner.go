package codeaudit

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

// RunConfig configures one `gofastr audit code` or MCP `dev_verify` run.
type RunConfig struct {
	Root            string
	Strict          bool
	DisableS1       bool
	RulesFile       string
	BaselinePath    string
	Analyzers       []string
	ContractsConfig *contracts.Config
	AuditConfig     *CodeAuditConfig
	Promote         []string
	Demote          []string
	NeuralAuditor   NeuralCodeAuditor
	BYOLLM          BYOLLMConfig
	// TargetFiles scopes file discovery to the directories containing these
	// project-relative paths (used by per-edit hooks to avoid whole-repo walks).
	TargetFiles []string
}

// Run executes contracts AST checks, custom rules, Local S1, and optional BYO-LLM triage.
func Run(ctx context.Context, cfg RunConfig) (*CodeGraph, error) {
	t0 := time.Now()
	absRoot, err := resolveAuditRoot(cfg.Root)
	if err != nil {
		return nil, err
	}

	cCfg, err := loadRunContractsConfig(absRoot, cfg)
	if err != nil {
		return nil, err
	}

	auditCfg, err := loadRunAuditConfig(absRoot, cfg)
	if err != nil {
		return nil, err
	}
	promotedSet, demotedSet, err := buildLaneOverrides(auditCfg, cfg.Promote, cfg.Demote)
	if err != nil {
		return nil, err
	}

	var pass *contracts.Pass
	if len(cfg.TargetFiles) > 0 {
		pass, err = contracts.NewPassForFiles(absRoot, cCfg, cfg.TargetFiles)
	} else {
		pass, err = contracts.NewPass(absRoot, cCfg)
	}
	if err != nil {
		return nil, err
	}
	tAST := time.Now()
	rep, err := contracts.Run(pass, contracts.RunOptions{Analyzers: cfg.Analyzers})
	if err != nil {
		return nil, err
	}
	if pass.Scoped() {
		dropScopedProjectAbsenceRules(rep)
	}
	alreadyFlagged := collectFlaggedAccessRoutes(rep)
	if err := applyRunBaseline(rep, cfg.BaselinePath); err != nil {
		return nil, err
	}
	usage := analyzers.ReadUsage(pass)
	mask := BuildCodeMask(pass)

	verifyFindings, auditFindings := partitionContractDiagnostics(rep, cCfg, mask, promotedSet, demotedSet)
	graph := &CodeGraph{
		Root:           absRoot,
		Usage:          usage,
		VerifyFindings: verifyFindings,
		AuditFindings:  auditFindings,
		PromotedRules:  sortedKeys(promotedSet),
		DemotedRules:   sortedKeys(demotedSet),
		Errors:         rep.Errors,
		Traces: []CodeTrace{{
			Stage:      StageContractAST,
			Model:      "tier0:contracts",
			Decision:   fmt.Sprintf("VERIFY(%d)_AUDIT(%d)", len(verifyFindings), len(auditFindings)),
			Confidence: 1.0,
			LatencyMs:  time.Since(tAST).Milliseconds(),
			Reason:     fmt.Sprintf("%d contract diagnostic(s) across %d app file(s)", len(rep.Diagnostics), len(pass.AppFiles())),
		}},
	}

	runOptionalAuditStages(ctx, cfg, pass, auditCfg, mask, usage, alreadyFlagged, graph)

	graph.HygieneScore, graph.RecipeScore = ComputeScores(graph)
	graph.DurationMs = time.Since(t0).Milliseconds()
	return graph, nil
}

func dropScopedProjectAbsenceRules(rep *contracts.Report) {
	if rep == nil || len(rep.Diagnostics) == 0 {
		return
	}
	kept := rep.Diagnostics[:0]
	for _, d := range rep.Diagnostics {
		switch d.RuleID {
		case contracts.RuleAuthNotWired,
			contracts.RuleUnregisteredPermission,
			contracts.RuleUntestedRoute,
			contracts.RuleEraseCover:
			continue
		}
		kept = append(kept, d)
	}
	rep.Diagnostics = kept
}

func loadRunContractsConfig(absRoot string, cfg RunConfig) (*contracts.Config, error) {
	var cCfg *contracts.Config
	if cfg.ContractsConfig != nil {
		cloned := *cfg.ContractsConfig
		cCfg = &cloned
	} else {
		var err error
		cCfg, err = contracts.LoadConfig(absRoot, "")
		if err != nil {
			return nil, err
		}
	}
	if cfg.Strict && cCfg.FailOn > contracts.SeverityWarn {
		cCfg.FailOn = contracts.SeverityWarn
	}
	return cCfg, nil
}

func applyRunBaseline(rep *contracts.Report, path string) error {
	if path == "" {
		return nil
	}
	b, err := contracts.ReadBaseline(path)
	if err != nil {
		return err
	}
	if b != nil {
		rep.ApplyBaseline(b)
	}
	return nil
}

func runOptionalAuditStages(ctx context.Context, cfg RunConfig, pass *contracts.Pass, auditCfg *CodeAuditConfig, mask *CodeMask, usage analyzers.Usage, alreadyFlagged map[string]bool, graph *CodeGraph) {
	if len(cfg.Analyzers) > 0 {
		return
	}
	applyCustomCodeConfig(pass, auditCfg, mask, graph)
	if !cfg.DisableS1 {
		runS1AndEscalation(ctx, cfg, pass, mask, usage, alreadyFlagged, graph)
	}
}

func resolveAuditRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		root = "."
	}
	return filepath.Abs(root)
}

func loadRunAuditConfig(absRoot string, cfg RunConfig) (*CodeAuditConfig, error) {
	if cfg.AuditConfig != nil {
		return cfg.AuditConfig, nil
	}
	if cfg.RulesFile != "" {
		return LoadConfigFile(cfg.RulesFile)
	}
	loaded, _, err := LoadConfigFromProject(absRoot)
	return loaded, err
}

func buildLaneOverrides(auditCfg *CodeAuditConfig, promote, demote []string) (map[string]bool, map[string]bool, error) {
	promoted := map[string]bool{}
	demoted := map[string]bool{}
	if err := applyConfigLaneOverrides(auditCfg, promoted, demoted); err != nil {
		return nil, nil, err
	}
	if err := applyCLILaneOverrides("--promote", promote, promoted, demoted); err != nil {
		return nil, nil, err
	}
	if err := applyCLILaneOverrides("--demote", demote, demoted, promoted); err != nil {
		return nil, nil, err
	}
	return promoted, demoted, nil
}

func applyConfigLaneOverrides(auditCfg *CodeAuditConfig, promoted, demoted map[string]bool) error {
	if auditCfg == nil {
		return nil
	}
	for _, id := range auditCfg.Promote {
		rule, ok := contracts.LookupRule(id)
		if !ok {
			return fmt.Errorf("code_audit.promote: unknown rule %q", id)
		}
		promoted[rule.ID] = true
	}
	for _, id := range auditCfg.Demote {
		rule, ok := contracts.LookupRule(id)
		if !ok {
			return fmt.Errorf("code_audit.demote: unknown rule %q", id)
		}
		if promoted[rule.ID] {
			return fmt.Errorf("code_audit: rule %q cannot appear in both promote and demote", rule.ID)
		}
		demoted[rule.ID] = true
	}
	return nil
}

func applyCLILaneOverrides(flag string, ids []string, target, opposite map[string]bool) error {
	for _, id := range ids {
		rule, ok := contracts.LookupRule(id)
		if !ok {
			return fmt.Errorf("%s: unknown rule %q", flag, id)
		}
		target[rule.ID] = true
		delete(opposite, rule.ID)
	}
	return nil
}

func collectFlaggedAccessRoutes(rep *contracts.Report) map[string]bool {
	out := map[string]bool{}
	for _, d := range rep.Diagnostics {
		rule, _ := contracts.LookupRule(d.RuleID)
		if pat := d.Evidence["pattern"]; pat != "" && isAccessGuardRule(d.RuleID, rule.Capability) {
			out[d.File+"|"+pat] = true
		}
	}
	return out
}

func partitionContractDiagnostics(rep *contracts.Report, cCfg *contracts.Config, mask *CodeMask, promoted, demoted map[string]bool) (verifyOut, auditOut []CodeFinding) {
	verifyOut = []CodeFinding{}
	auditOut = []CodeFinding{}
	for _, d := range rep.Diagnostics {
		cf, isBlocking, _ := diagnosticToFinding(d, cCfg, mask, promoted, demoted)
		if isBlocking {
			verifyOut = append(verifyOut, cf)
		} else {
			auditOut = append(auditOut, cf)
		}
	}
	return verifyOut, auditOut
}

func diagnosticToFinding(d contracts.Diagnostic, cCfg *contracts.Config, mask *CodeMask, promoted, demoted map[string]bool) (CodeFinding, bool, contracts.Rule) {
	sev := effectiveDiagnosticSeverity(d, promoted, demoted)
	isBlocking := sev >= cCfg.FailOn
	lane := LaneAudit
	laneHint := fmt.Sprintf("Promote to `gofastr verify` error: add `%s: error` under `contracts.rules:` in gofastr.settings.yml", d.RuleID)
	if isBlocking {
		lane = LaneVerify
		laneHint = fmt.Sprintf("Move to optional `gofastr audit code`: add `%s: advisory` under `contracts.rules:` in gofastr.settings.yml", d.RuleID)
	}
	rule, _ := contracts.LookupRule(d.RuleID)
	return CodeFinding{
		RuleID:     d.RuleID,
		Lane:       lane,
		Kind:       kindForCapability(rule.Capability),
		Advisory:   !isBlocking,
		Severity:   sev.String(),
		File:       d.File,
		Line:       d.Line,
		SymbolSlot: mask.FileToSlot[d.File],
		RecipeID:   recipeForContractRule(d.RuleID),
		Summary:    d.Message,
		Evidence:   formatEvidenceMap(d.Evidence),
		FixHint:    nonEmpty(d.Suggestion, rule.Fix),
		LaneHint:   laneHint,
		Stage:      StageContractAST,
		Confidence: 1.0,
	}, isBlocking, rule
}

func effectiveDiagnosticSeverity(d contracts.Diagnostic, promoted, demoted map[string]bool) contracts.Severity {
	if promoted[d.RuleID] {
		return contracts.SeverityError
	}
	if demoted[d.RuleID] {
		return contracts.SeverityInfo
	}
	return d.Severity
}

func applyCustomCodeConfig(pass *contracts.Pass, auditCfg *CodeAuditConfig, mask *CodeMask, graph *CodeGraph) {
	if auditCfg == nil {
		return
	}
	tCustom := time.Now()
	vCustom, aCustom := evaluateCustomCodeConfig(pass, auditCfg, mask)
	graph.VerifyFindings = append(graph.VerifyFindings, vCustom...)
	graph.AuditFindings = append(graph.AuditFindings, aCustom...)
	graph.Traces = append(graph.Traces, CodeTrace{
		Stage:      StageCustomRule,
		Model:      "code_audit:custom",
		Decision:   fmt.Sprintf("VERIFY(%d)_AUDIT(%d)", len(vCustom), len(aCustom)),
		Confidence: 1.0,
		LatencyMs:  time.Since(tCustom).Milliseconds(),
	})
}

func runS1AndEscalation(ctx context.Context, cfg RunConfig, pass *contracts.Pass, mask *CodeMask, usage analyzers.Usage, alreadyFlagged map[string]bool, graph *CodeGraph) {
	var settledSlots map[string]bool
	fullySettled := false
	if cfg.NeuralAuditor != nil {
		nFindings, nEsc, settled, nTrace, allSettled := runNeuralCodePass(ctx, cfg.NeuralAuditor, pass, mask, usage, alreadyFlagged)
		if nTrace.Stage != "" {
			graph.Traces = append(graph.Traces, nTrace)
		}
		if len(settled) > 0 {
			graph.AuditFindings = append(graph.AuditFindings, nFindings...)
			graph.Escalations = append(graph.Escalations, nEsc...)
			settledSlots = settled
		}
		fullySettled = allSettled
	}
	if !fullySettled {
		s1Findings, s1Esc, s1Traces := evaluateCodeLocalS1(pass, mask, usage, alreadyFlagged, settledSlots)
		appendUniqueAuditFindings(graph, s1Findings)
		graph.Escalations = append(graph.Escalations, s1Esc...)
		graph.Traces = append(graph.Traces, s1Traces...)
	} else {
		appendUniqueAuditFindings(graph, evalDeterministicSQL(pass, mask, usage.Entities.TenantScoped > 0))
	}
	if len(graph.Escalations) > 0 && cfg.BYOLLM.Enabled() {
		llmFindings, remEsc, llmTrace := EscalateBorderlineToBYOLLM(ctx, cfg.BYOLLM, graph.Escalations, mask)
		appendUniqueAuditFindings(graph, llmFindings)
		graph.Escalations = remEsc
		graph.Traces = append(graph.Traces, llmTrace)
	}
	graph.AuditFindings = preferLocatedFindings(graph.AuditFindings)
}

// The neural prompt describes the whole file. A matching local diagnosis
// already gives every affected line, so keep those locations only.
func preferLocatedFindings(findings []CodeFinding) []CodeFinding {
	type fileRule struct{ slot, rule string }
	located := map[fileRule]bool{}
	for _, f := range findings {
		if f.Stage == StageCalibratedS1 && f.Line > 1 && strings.HasPrefix(f.SymbolSlot, "$FILE") {
			located[fileRule{f.SymbolSlot, f.RuleID}] = true
		}
	}
	return slices.DeleteFunc(findings, func(f CodeFinding) bool {
		return (f.Stage == StageNeuralGGUF || f.Stage == StageBYOLLM) && f.Line == 1 && located[fileRule{f.SymbolSlot, f.RuleID}]
	})
}

func findingDedupKey(f CodeFinding) string {
	return fmt.Sprintf("%s|%s|%d", f.RuleID, f.File, f.Line)
}

func appendUniqueAuditFindings(graph *CodeGraph, incoming []CodeFinding) {
	seen := make(map[string]bool, len(graph.AuditFindings))
	for _, f := range graph.AuditFindings {
		seen[findingDedupKey(f)] = true
	}
	for _, f := range incoming {
		key := findingDedupKey(f)
		if seen[key] {
			continue
		}
		seen[key] = true
		graph.AuditFindings = append(graph.AuditFindings, f)
	}
}

func evaluateCustomCodeConfig(p *contracts.Pass, cfg *CodeAuditConfig, mask *CodeMask) (verifyOut, auditOut []CodeFinding) {
	verifyOut = append(verifyOut, evalProtectedRoutePrefixes(p, cfg.ProtectedRoutePrefixes, mask)...)
	verifyOut = append(verifyOut, evalRequireTestsFor(p, cfg.RequireTestsFor)...)
	vRules, aRules := evalCustomPatternRules(p, cfg.Rules)
	verifyOut = append(verifyOut, vRules...)
	auditOut = append(auditOut, aRules...)
	return verifyOut, auditOut
}

func evalProtectedRoutePrefixes(p *contracts.Pass, prefixes []string, mask *CodeMask) []CodeFinding {
	if len(prefixes) == 0 {
		return nil
	}
	var out []CodeFinding
	for _, r := range analyzers.Routes(p).Routes {
		if r.Guarded {
			continue
		}
		if pref, matched := matchProtectedRoutePrefix(r.Pattern, prefixes); matched {
			out = append(out, CodeFinding{
				RuleID:     "custom.protected_route_prefix",
				Lane:       LaneVerify,
				Kind:       "security",
				Advisory:   false,
				Severity:   "error",
				File:       r.File,
				Line:       r.Line,
				SymbolSlot: mask.RouteToSlot[r.Method+" "+r.Pattern],
				RecipeID:   "auth",
				Summary:    fmt.Sprintf("%s %s matches protected_route_prefixes %q with no access guard", r.Method, r.Pattern, pref),
				FixHint:    "Mount this route inside an access-guarded route group (routegroup.WithAccess(auth.RequireSession())).",
				Stage:      StageCustomRule,
				Confidence: 1.0,
			})
		}
	}
	return out
}

func matchProtectedRoutePrefix(pattern string, prefixes []string) (string, bool) {
	for _, pref := range prefixes {
		trimmed := strings.TrimSpace(pref)
		if trimmed == "" {
			continue
		}
		norm := "/" + strings.Trim(trimmed, "/")
		if norm == "/" {
			if strings.HasPrefix(pattern, "/") {
				return "/", true
			}
			continue
		}
		if pattern == norm || strings.HasPrefix(pattern, norm+"/") {
			return norm, true
		}
	}
	return "", false
}

func evalRequireTestsFor(p *contracts.Pass, prefixes []string) []CodeFinding {
	if len(prefixes) == 0 {
		return nil
	}
	pkgTests := map[string]bool{}
	for _, f := range p.TestFiles() {
		pkgTests[filepath.ToSlash(filepath.Dir(f.Rel))] = true
	}
	flaggedDir := map[string]bool{}
	var out []CodeFinding
	for _, f := range p.AppFiles() {
		rel := filepath.ToSlash(f.Rel)
		dir := filepath.ToSlash(filepath.Dir(rel))
		if flaggedDir[dir] || pkgTests[dir] {
			continue
		}
		if pref, matched := matchRequiredTestPrefix(rel, dir, prefixes); matched {
			flaggedDir[dir] = true
			out = append(out, CodeFinding{
				RuleID:     "custom.require_tests_for",
				Lane:       LaneVerify,
				Kind:       "testing",
				Advisory:   false,
				Severity:   "error",
				File:       f.Rel,
				Line:       1,
				RecipeID:   "testing-hygiene",
				Summary:    fmt.Sprintf("package %q matches require_tests_for %q but has no *_test.go file", dir, pref),
				FixHint:    "Add a *_test.go file exercising this package's routes, screens, or handlers.",
				Stage:      StageCustomRule,
				Confidence: 1.0,
			})
		}
	}
	return out
}

func matchRequiredTestPrefix(rel, dir string, prefixes []string) (string, bool) {
	for _, pref := range prefixes {
		base := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(pref)), "./"), "/")
		if base == "" {
			continue
		}
		if rel == base || dir == base || strings.HasPrefix(rel, base+"/") {
			return pref, true
		}
	}
	return "", false
}

func evalCustomPatternRules(p *contracts.Pass, rules []CustomCodeRule) (verifyOut, auditOut []CodeFinding) {
	for _, r := range rules {
		vRule, aRule := evalSingleCustomRule(p, r)
		verifyOut = append(verifyOut, vRule...)
		auditOut = append(auditOut, aRule...)
	}
	return verifyOut, auditOut
}

func evalSingleCustomRule(p *contracts.Pass, r CustomCodeRule) (verifyOut, auditOut []CodeFinding) {
	var re *regexp.Regexp
	if r.ForbidPattern != "" {
		re = regexp.MustCompile(r.ForbidPattern)
	}
	for _, f := range p.AppFiles() {
		if !matchAnyFileGlob(f.Rel, r.Files) {
			continue
		}
		hitLine, evidence := matchCustomRuleInFile(p, r, re, f.Rel)
		if hitLine == 0 {
			continue
		}
		cf := buildCustomRuleFinding(r, f.Rel, hitLine, evidence)
		if cf.Advisory {
			auditOut = append(auditOut, cf)
		} else {
			verifyOut = append(verifyOut, cf)
		}
	}
	return verifyOut, auditOut
}

func matchCustomRuleInFile(p *contracts.Pass, r CustomCodeRule, re *regexp.Regexp, rel string) (int, string) {
	if r.ForbidImport != "" {
		if line, ev := findForbiddenImport(p, rel, r.ForbidImport); line > 0 {
			return line, ev
		}
	}
	if re != nil {
		return findForbiddenPattern(p, rel, r.ForbidPattern, re)
	}
	return 0, ""
}

func findForbiddenImport(p *contracts.Pass, rel, forbidImport string) (int, string) {
	af, ok := p.AST(rel)
	if !ok {
		return 0, ""
	}
	for _, imp := range af.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if target == forbidImport || strings.HasPrefix(target, forbidImport+"/") {
			return p.Position(imp.Pos()).Line, "import=" + target
		}
	}
	return 0, ""
}

func findForbiddenPattern(p *contracts.Pass, rel, rawPattern string, re *regexp.Regexp) (int, string) {
	for idx, ln := range p.Lines(rel) {
		if re.MatchString(ln) {
			return idx + 1, "pattern=" + rawPattern
		}
	}
	return 0, ""
}

func buildCustomRuleFinding(r CustomCodeRule, rel string, hitLine int, evidence string) CodeFinding {
	advisory := r.IsAdvisory()
	lane := LaneVerify
	sev := "error"
	if advisory {
		lane = LaneAudit
		sev = "info"
	}
	return CodeFinding{
		RuleID:     r.ID,
		Lane:       lane,
		Kind:       r.Kind,
		Advisory:   advisory,
		Severity:   sev,
		File:       rel,
		Line:       hitLine,
		RecipeID:   r.Recipe,
		Summary:    nonEmpty(r.Summary, fmt.Sprintf("Custom rule %s matched %s", r.ID, rel)),
		Evidence:   evidence,
		FixHint:    nonEmpty(r.Fix, "Follow the team's declared GoFastr recipe instead."),
		Stage:      StageCustomRule,
		Confidence: 1.0,
	}
}

// ComputeScores returns the 0–100 hygiene and recipe scores for a CodeGraph's findings.
func ComputeScores(g *CodeGraph) (hygiene, recipe float64) {
	hygiene = 100.0
	recipe = 100.0
	for _, f := range g.VerifyFindings {
		if f.Kind == "recipe" {
			recipe -= 14.0
		} else {
			hygiene -= 15.0
		}
	}
	for _, f := range g.AuditFindings {
		if f.Kind == "recipe" {
			recipe -= 8.0
		} else {
			hygiene -= 6.0
		}
	}
	if hygiene < 0 {
		hygiene = 0
	}
	if recipe < 0 {
		recipe = 0
	}
	return hygiene, recipe
}

func kindForCapability(c contracts.Capability) string {
	switch c {
	case contracts.CapAI:
		return "recipe"
	case contracts.CapSecurity, contracts.CapPermissions:
		return "security"
	case contracts.CapTesting:
		return "testing"
	case contracts.CapRendering:
		return "style"
	default:
		return "hygiene"
	}
}

func recipeForContractRule(ruleID string) string {
	switch ruleID {
	case contracts.RuleHandrolledHTMLPage, contracts.RuleBespokeCSS, contracts.RuleInlineStyle:
		return "screens-layout"
	case contracts.RuleHandrolledAuth, contracts.RuleAuthNotWired, contracts.RuleUnguardedMutation, contracts.RuleUnguardedSensitiveGet:
		return "auth"
	case contracts.RuleTenantMisconfigured, contracts.RuleUnscopedPII:
		return "multi-tenant"
	case contracts.RuleHandrolledCRUD, contracts.RuleEntityRouteByHand:
		return "entities-crud"
	case contracts.RuleRawSQLOverRepo:
		return "raw-sql-hygiene"
	case contracts.RuleHandrolledMiddleware, contracts.RuleSafeDefaultOff, contracts.RuleForeignRouter:
		return "middleware"
	case contracts.RuleHandrolledComponent, contracts.RuleHandrolledUIPattern, contracts.RuleHandrolledScript:
		return "ui-components"
	case contracts.RuleMissingTests, contracts.RuleRouteNotExercised, contracts.RuleEntityNotExercised, contracts.RulePermissionNotExercised:
		return "testing-hygiene"
	case contracts.RuleUnverifiedWebhook:
		return "webhooks"
	case contracts.RuleHandrolledBackgroundJob:
		return "background-jobs"
	case contracts.RuleHandrolledSSE, contracts.RuleBespokeEventSource:
		return "realtime-polling"
	case contracts.RuleHandrolledFileUpload:
		return "uploads-storage"
	case contracts.RuleHandrolledBattery:
		return "batteries"
	default:
		return ""
	}
}

func formatEvidenceMap(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%s", k, m[k]))
	}
	return strings.Join(parts, " ")
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func isAccessGuardRule(ruleID string, capability contracts.Capability) bool {
	if capability == contracts.CapSecurity || capability == contracts.CapPermissions {
		return true
	}
	switch ruleID {
	case contracts.RuleTenantMisconfigured, contracts.RuleUnverifiedWebhook:
		return true
	}
	return false
}
