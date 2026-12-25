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

// RunConfig configures one `gofastr audit code` (or MCP `dev_verify`) run.
type RunConfig struct {
	Root        string
	Strict      bool // lower verify lane fail-on floor to warn (same as `gofastr verify --strict`)
	DisableS1   bool // deterministic contract + custom rules only
	RulesFile   string
	AuditConfig *CodeAuditConfig
	// Promote / Demote allow temporary CLI movement of rules between verify (blocking) and audit (advisory).
	Promote       []string
	Demote        []string
	NeuralAuditor NeuralCodeAuditor
	BYOLLM        BYOLLMConfig
}

// Run executes the shared `framework/contracts` deterministic AST pass, partitions
// diagnostics into blocking `verify` errors vs. advisory `audit` best practices
// (honoring promotions/demotions), evaluates custom `code_audit:` rules, and runs
// Tier 1 Calibrated Local S1 + optional Tier 2 BYO-LLM over borderline items.
func Run(ctx context.Context, cfg RunConfig) (*CodeGraph, error) {
	t0 := time.Now()
	root := cfg.Root
	if strings.TrimSpace(root) == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}

	cCfg, err := contracts.LoadConfig(absRoot, "")
	if err != nil {
		return nil, err
	}
	if cfg.Strict {
		cCfg.FailOn = contracts.SeverityWarn
	}

	auditCfg := cfg.AuditConfig
	if auditCfg == nil {
		if cfg.RulesFile != "" {
			loaded, err := LoadConfigFile(cfg.RulesFile)
			if err != nil {
				return nil, err
			}
			auditCfg = loaded
		} else {
			loaded, _, err := LoadConfigFromProject(absRoot)
			if err != nil {
				return nil, err
			}
			auditCfg = loaded
		}
	}

	promotedSet := map[string]bool{}
	demotedSet := map[string]bool{}
	if auditCfg != nil {
		for _, id := range auditCfg.Promote {
			promotedSet[id] = true
		}
		for _, id := range auditCfg.Demote {
			demotedSet[id] = true
		}
	}
	for _, id := range cfg.Promote {
		if _, ok := contracts.LookupRule(id); !ok {
			return nil, fmt.Errorf("--promote: unknown rule %q", id)
		}
		promotedSet[id] = true
		delete(demotedSet, id)
	}
	for _, id := range cfg.Demote {
		if _, ok := contracts.LookupRule(id); !ok {
			return nil, fmt.Errorf("--demote: unknown rule %q", id)
		}
		demotedSet[id] = true
		delete(promotedSet, id)
	}

	pass, err := contracts.NewPass(absRoot, cCfg)
	if err != nil {
		return nil, err
	}
	tAST := time.Now()
	rep, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		return nil, err
	}
	usage := analyzers.ReadUsage(pass)
	mask := BuildCodeMask(pass)

	graph := &CodeGraph{
		Root:           absRoot,
		Usage:          usage,
		VerifyFindings: []CodeFinding{},
		AuditFindings:  []CodeFinding{},
		PromotedRules:  sortedKeys(promotedSet),
		DemotedRules:   sortedKeys(demotedSet),
	}

	alreadyFlagged := map[string]bool{}
	for _, d := range rep.Diagnostics {
		sev := d.Severity
		if promotedSet[d.RuleID] {
			sev = contracts.SeverityError
		} else if demotedSet[d.RuleID] {
			sev = contracts.SeverityInfo
		}
		isBlocking := sev >= cCfg.FailOn
		lane := LaneAudit
		laneHint := fmt.Sprintf("Promote to `gofastr verify` error: add `%s: error` under `contracts.rules:` in gofastr.settings.yml", d.RuleID)
		if isBlocking {
			lane = LaneVerify
			laneHint = fmt.Sprintf("Move to optional `gofastr audit code`: add `%s: advisory` under `contracts.rules:` in gofastr.settings.yml", d.RuleID)
		}

		rule, _ := contracts.LookupRule(d.RuleID)
		cf := CodeFinding{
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
		}
		if pat := d.Evidence["pattern"]; pat != "" {
			alreadyFlagged[d.File+"|"+pat] = true
		}
		if isBlocking {
			graph.VerifyFindings = append(graph.VerifyFindings, cf)
		} else {
			graph.AuditFindings = append(graph.AuditFindings, cf)
		}
	}

	graph.Traces = append(graph.Traces, CodeTrace{
		Stage:      StageContractAST,
		Model:      "tier0:contracts",
		Decision:   fmt.Sprintf("VERIFY(%d)_AUDIT(%d)", len(graph.VerifyFindings), len(graph.AuditFindings)),
		Confidence: 1.0,
		LatencyMs:  time.Since(tAST).Milliseconds(),
		Reason:     fmt.Sprintf("%d contract diagnostic(s) across %d app file(s)", len(rep.Diagnostics), len(pass.AppFiles())),
	})

	// Evaluate custom team rules from `code_audit:`.
	if auditCfg != nil {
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

	// Tier 1 / Pass 2: Optional pure-Go GGUF neural triage (lazy-loaded, verified by AST gate),
	// falling back seamlessly to built-in zero-download calibrated Local S1.
	if !cfg.DisableS1 {
		settledByGGUF := false
		if cfg.NeuralAuditor != nil {
			nFindings, nEsc, nTrace, ok := RunNeuralCodePass(ctx, cfg.NeuralAuditor, pass, mask, usage, alreadyFlagged)
			if nTrace.Stage != "" {
				graph.Traces = append(graph.Traces, nTrace)
			}
			if ok {
				graph.AuditFindings = append(graph.AuditFindings, nFindings...)
				graph.Escalations = append(graph.Escalations, nEsc...)
				settledByGGUF = true
			}
		}
		if !settledByGGUF {
			s1Findings, s1Esc, s1Traces := EvaluateCodeLocalS1(pass, mask, usage, alreadyFlagged)
			graph.AuditFindings = append(graph.AuditFindings, s1Findings...)
			graph.Escalations = append(graph.Escalations, s1Esc...)
			graph.Traces = append(graph.Traces, s1Traces...)
		}

		// Tier 2: Optional BYO-LLM escalation ONLY for ESCALATE items.
		if len(graph.Escalations) > 0 && cfg.BYOLLM.Enabled() {
			llmFindings, remEsc, llmTrace := EscalateBorderlineToBYOLLM(ctx, cfg.BYOLLM, graph.Escalations, mask)
			graph.AuditFindings = append(graph.AuditFindings, llmFindings...)
			graph.Escalations = remEsc
			graph.Traces = append(graph.Traces, llmTrace)
		}
	}

	graph.HygieneScore, graph.RecipeScore = computeScores(graph)
	graph.DurationMs = time.Since(t0).Milliseconds()
	return graph, nil
}

func evaluateCustomCodeConfig(p *contracts.Pass, cfg *CodeAuditConfig, mask *CodeMask) (verifyOut, auditOut []CodeFinding) {
	// 1. Custom protected_route_prefixes.
	if len(cfg.ProtectedRoutePrefixes) > 0 {
		for _, r := range analyzers.Routes(p).Routes {
			if r.Guarded {
				continue
			}
			for _, pref := range cfg.ProtectedRoutePrefixes {
				pref = "/" + strings.Trim(strings.TrimSpace(pref), "/")
				if r.Pattern == pref || strings.HasPrefix(r.Pattern, pref+"/") {
					verifyOut = append(verifyOut, CodeFinding{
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
						FixHint:    "Mount this route inside an access-guarded route group (routegroup.WithAccess / auth.RequireAuth).",
						Stage:      StageCustomRule,
						Confidence: 1.0,
					})
					break
				}
			}
		}
	}

	// 2. Custom require_tests_for directory prefixes.
	if len(cfg.RequireTestsFor) > 0 {
		pkgTests := map[string]bool{}
		for _, f := range p.TestFiles() {
			pkgTests[filepath.ToSlash(filepath.Dir(f.Rel))] = true
		}
		flaggedDir := map[string]bool{}
		for _, f := range p.AppFiles() {
			rel := filepath.ToSlash(f.Rel)
			dir := filepath.ToSlash(filepath.Dir(rel))
			if flaggedDir[dir] || pkgTests[dir] {
				continue
			}
			for _, pref := range cfg.RequireTestsFor {
				normPref := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(pref)), "./")
				if strings.HasPrefix(rel, normPref) || dir == strings.TrimSuffix(normPref, "/") {
					flaggedDir[dir] = true
					verifyOut = append(verifyOut, CodeFinding{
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
					break
				}
			}
		}
	}

	// 3. Custom rules (forbid_import / forbid_pattern).
	for _, r := range cfg.Rules {
		var re *regexp.Regexp
		if r.ForbidPattern != "" {
			re = regexp.MustCompile(r.ForbidPattern)
		}
		for _, f := range p.AppFiles() {
			if !matchAnyFileGlob(f.Rel, r.Files) {
				continue
			}
			hitLine := 0
			evidence := ""
			if r.ForbidImport != "" {
				if af, ok := p.AST(f.Rel); ok {
					for _, imp := range af.Imports {
						if target, err := strconv.Unquote(imp.Path.Value); err == nil {
							if target == r.ForbidImport || strings.HasPrefix(target, r.ForbidImport+"/") {
								hitLine = p.Position(imp.Pos()).Line
								evidence = "import=" + target
								break
							}
						}
					}
				}
			}
			if hitLine == 0 && re != nil {
				if lines := p.Lines(f.Rel); len(lines) > 0 {
					for idx, ln := range lines {
						if re.MatchString(ln) {
							hitLine = idx + 1
							evidence = "pattern=" + r.ForbidPattern
							break
						}
					}
				}
			}
			if hitLine == 0 {
				continue
			}
			advisory := r.IsAdvisory()
			lane := LaneVerify
			sev := "error"
			if advisory {
				lane = LaneAudit
				sev = "info"
			}
			cf := CodeFinding{
				RuleID:     r.ID,
				Lane:       lane,
				Kind:       r.Kind,
				Advisory:   advisory,
				Severity:   sev,
				File:       f.Rel,
				Line:       hitLine,
				RecipeID:   r.Recipe,
				Summary:    nonEmpty(r.Summary, fmt.Sprintf("Custom rule %s matched %s", r.ID, f.Rel)),
				Evidence:   evidence,
				FixHint:    nonEmpty(r.Fix, "Follow the team's declared GoFastr recipe instead."),
				Stage:      StageCustomRule,
				Confidence: 1.0,
			}
			if advisory {
				auditOut = append(auditOut, cf)
			} else {
				verifyOut = append(verifyOut, cf)
			}
		}
	}
	return verifyOut, auditOut
}

func computeScores(g *CodeGraph) (hygiene, recipe float64) {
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
