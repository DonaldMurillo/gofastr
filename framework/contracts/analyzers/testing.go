package analyzers

import (
	"bufio"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "testing",
		Doc:  "Semantic coverage: which routes, permissions, roles, entity operations, lifecycle hooks, and event subscribers a test run actually exercised.",
		Rules: []string{
			contracts.RuleRouteNotExercised,
			contracts.RulePermissionNotExercised,
			contracts.RuleEntityNotExercised,
			contracts.RuleCoverageBelowMinimum,
			contracts.RuleDisabledTest,
			contracts.RuleNoCoverageManifest,
			contracts.RuleCoverageManifestBroken,
			contracts.RuleHookNotFired,
			contracts.RuleEventNotEmitted,
			contracts.RuleRoleNotExercised,
		},
		Run: runTesting,
	})
}

func runTesting(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	out := disabledTests(p)
	out = append(out, lineCoverage(p)...)
	out = append(out, semanticCoverage(p)...)
	return out, nil
}

func semanticCoverage(p *contracts.Pass) []contracts.Diagnostic {
	cfg := p.Config.Coverage
	if !cfg.Routes && !cfg.Permissions && !cfg.Entities {
		return nil
	}
	table, entities, hooks, subs, roles := Routes(p), Entities(p), Hooks(p), EventSubs(p), Roles(p)
	var permissions map[string]permUse
	if cfg.Permissions {
		permissions = declaredPermissions(p, entities)
	}
	if !table.Registered && len(entities) == 0 && len(hooks) == 0 &&
		len(subs) == 0 && len(roles) == 0 && len(permissions) == 0 {
		return nil
	}
	manifest, err := semcov.Read(semcov.DirFor(p.Root))
	if err != nil {
		return unreadManifest(err)
	}
	return collectUncovered(p, cfg, manifest, table, entities, hooks, subs, roles, permissions)
}

func collectUncovered(p *contracts.Pass, cfg contracts.CoverageConfig, manifest *semcov.Manifest, table *RouteTable, entities []EntityInfo, hooks []HookDecl, subs []EventSub, roles []RoleGrant, permissions map[string]permUse) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	if cfg.Routes {
		out = append(out, uncovered(table.Routes, func(r Route) bool {
			return recordCoverage(p, contracts.RuleRouteNotExercised, r.Method+" "+r.Pattern, coveredRoute(manifest, r))
		}, func(r Route) contracts.Diagnostic {
			return unexercised(p, contracts.RuleRouteNotExercised, r.File, r.Pos,
				fmt.Sprintf("no recorded test request reached %s %s", r.Method, r.Pattern),
				map[string]string{"method": r.Method, "pattern": r.Pattern})
		})...)
	}
	if cfg.Entities {
		out = append(out, uncoveredEntities(p, manifest, entities, hooks, subs)...)
	}
	if cfg.Permissions {
		out = append(out, uncoveredPermissions(p, manifest, permissions)...)
		out = append(out, uncovered(roles, func(r RoleGrant) bool {
			return recordCoverage(p, contracts.RuleRoleNotExercised, r.Role, manifest.CoveredRole(r.Role))
		}, func(r RoleGrant) contracts.Diagnostic {
			return unexercised(p, contracts.RuleRoleNotExercised, r.File, r.Pos,
				fmt.Sprintf("no recorded test request carried the %q role", r.Role),
				map[string]string{"role": r.Role})
		})...)
	}
	return out
}

func uncoveredEntities(p *contracts.Pass, manifest *semcov.Manifest, entities []EntityInfo, hooks []HookDecl, subs []EventSub) []contracts.Diagnostic {
	out := uncovered(entities, func(e EntityInfo) bool {
		return !e.Exposed() || recordCoverage(p, contracts.RuleEntityNotExercised, e.Name, manifest.CoveredEntity(e.Name))
	}, func(e EntityInfo) contracts.Diagnostic {
		return unexercised(p, contracts.RuleEntityNotExercised, e.File, e.Pos,
			fmt.Sprintf("no recorded test exercised any CRUD operation on entity %q", e.Name),
			map[string]string{"entity": e.Name})
	})
	out = append(out, uncovered(hooks, func(h HookDecl) bool {
		return recordCoverage(p, contracts.RuleHookNotFired, h.Entity+" "+h.Type, manifest.CoveredHook(h.Entity, h.Type))
	}, func(h HookDecl) contracts.Diagnostic {
		return unexercised(p, contracts.RuleHookNotFired, h.File, h.Pos,
			fmt.Sprintf("the %s hook on %q never ran during the recorded test run", h.Type, h.Entity),
			map[string]string{"entity": h.Entity, "hook": h.Type})
	})...)
	return append(out, uncovered(subs, func(s EventSub) bool {
		return recordCoverage(p, contracts.RuleEventNotEmitted, s.Type, manifest.CoveredEvent(s.Type))
	}, func(s EventSub) contracts.Diagnostic {
		return unexercised(p, contracts.RuleEventNotEmitted, s.File, s.Pos,
			fmt.Sprintf("nothing published %q during the recorded test run, so this subscriber never ran", s.Type),
			map[string]string{"event": s.Type})
	})...)
}

func unreadManifest(err error) []contracts.Diagnostic {
	if errors.Is(err, fs.ErrNotExist) {
		return []contracts.Diagnostic{{
			RuleID:  contracts.RuleNoCoverageManifest,
			File:    semcov.FileName,
			Message: "no semantic-coverage manifest: the route, permission, and entity coverage checks did not run",
		}}
	}
	return []contracts.Diagnostic{{
		RuleID:     contracts.RuleCoverageManifestBroken,
		File:       semcov.FileName,
		Message:    "semantic-coverage manifest is unreadable: " + err.Error(),
		Suggestion: "delete " + semcov.FileName + " and re-run `go test ./...`",
	}}
}

// coveredRoute looks a screen up by the pattern its router serves it
// under, which is what a test run records: /reports/{id} is /reports/:id.
func coveredRoute(m *semcov.Manifest, r Route) bool {
	if r.Screen {
		return m.CoveredRoute(r.Method, app.CanonicalRoutePattern(r.Pattern))
	}
	return m.CoveredRoute(r.Method, r.Pattern)
}

func recordCoverage(p *contracts.Pass, rule, target string, covered bool) bool {
	if covered {
		p.RecordCovered(rule, target)
	}
	return covered
}

func uncovered[T any](items []T, covered func(T) bool, finding func(T) contracts.Diagnostic) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, item := range items {
		if !covered(item) {
			out = append(out, finding(item))
		}
	}
	return out
}

func unexercised(p *contracts.Pass, ruleID, file string, pos token.Pos, msg string, evidence map[string]string) contracts.Diagnostic {
	d := diag(p, ruleID, file, pos, msg)
	d.Evidence = evidence
	return d
}

func uncoveredPermissions(p *contracts.Pass, manifest *semcov.Manifest, declared map[string]permUse) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, name := range sortedKeys(declared) {
		if manifest.CoveredPermission(name) {
			p.RecordCovered(contracts.RulePermissionNotExercised, name)
			continue
		}
		site := declared[name]
		out = append(out, unexercised(p, contracts.RulePermissionNotExercised, site.File, site.Pos,
			fmt.Sprintf("permission %q was never evaluated during the recorded test run", name),
			map[string]string{"permission": name}))
	}
	return out
}

func declaredPermissions(p *contracts.Pass, entities []EntityInfo) map[string]permUse {
	out := map[string]permUse{}
	names := permissionNames(p)
	for _, uses := range [][]permUse{names.Checks, names.CoverageOnly} {
		for _, use := range uses {
			if _, seen := out[use.Name]; !seen && looksLikePermission(use.Name) {
				out[use.Name] = use
			}
		}
	}
	for _, e := range entities {
		for _, perm := range e.AccessPermissions {
			if _, seen := out[perm]; !seen {
				out[perm] = permUse{Name: perm, File: e.File, Pos: e.Pos}
			}
		}
	}
	return out
}

func looksLikePermission(s string) bool {
	i := strings.Index(s, ":")
	return i > 0 && i < len(s)-1 && !strings.ContainsAny(s, " /\\")
}

var (
	laneBoundaryPhrases = []string{
		"not set", "unavailable", "not available", "requires /bin/sh",
		"requires docker", "no usable chromium", "no sandbox backend",
		"not supported on", "only runs on", "live agent tests",
		"short mode", "-short",
	}
	debtPhrases = []string{
		"not yet", "todo", "temporarily disabled", "restore this test",
		"restore once", "being reimplemented", "no session cookie",
		"flaky", "fixme", "broken",
	}
)

func disabledTests(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, f := range p.TestFiles() {
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		body, _ := p.Source(f.Rel)
		out = append(out, ruleDisabledTests(newLintSource(f.Rel, string(body), p.FileSet(), file))...)
	}
	return out
}

func ruleDisabledTests(src lintSource) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	ast.Inspect(src.file, func(n ast.Node) bool {
		call, ok := testSkipCall(n)
		if !ok {
			return true
		}
		lineNo := src.fset.Position(n.Pos()).Line
		if hasLegacyAnnotation(src.lines, src.comments, lineNo, "allow-skip:") || guardedByShort(src.lines, lineNo) {
			return true
		}
		msg := strings.ToLower(strings.Join(skipStringArgs(call.Args), " "))
		if !containsAnyPhrase(msg, laneBoundaryPhrases) && containsAnyPhrase(msg, debtPhrases) {
			out = append(out, src.diagnostic(contracts.RuleDisabledTest, n.Pos(),
				"this skip defers work rather than marking a lane boundary: the suite reports it as a pass"))
		}
		return true
	})
	return out
}

func testSkipCall(n ast.Node) (*ast.CallExpr, bool) {
	recv, method, call, ok := selectorCall(n)
	if !ok || (method != "Skip" && method != "Skipf" && method != "SkipNow") {
		return nil, false
	}
	id, ok := recv.(*ast.Ident)
	return call, ok && (id.Name == "t" || id.Name == "b")
}

func skipStringArgs(args []ast.Expr) []string {
	var messages []string
	for _, argument := range args {
		ast.Inspect(argument, func(node ast.Node) bool {
			if expr, ok := node.(ast.Expr); ok {
				if message, ok := stringLit(expr); ok {
					messages = append(messages, message)
					return false
				}
			}
			return true
		})
	}
	return messages
}

func containsAnyPhrase(s string, phrases []string) bool {
	for _, p := range phrases {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

func guardedByShort(lines []string, lineNo int) bool {
	for i, seen := lineNo-2, 0; i >= 0 && seen < 4; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		seen++
		if strings.Contains(trimmed, "testing.Short()") {
			return true
		}
		if trimmed == "}" || strings.HasPrefix(trimmed, "func ") {
			return false
		}
	}
	return false
}

var coverageProfiles = []string{"coverage.out", ".gofastr/coverage.out", "cover.out", "coverage.txt"}

func lineCoverage(p *contracts.Pass) []contracts.Diagnostic {
	cfg := p.Config.Coverage
	if !cfg.MinimumSet {
		return nil
	}
	profile := cfg.Profile
	if profile == "" {
		for _, candidate := range coverageProfiles {
			if _, err := os.Stat(filepath.Join(p.Root, candidate)); err == nil {
				profile = candidate
				break
			}
		}
	}
	if profile == "" {
		return []contracts.Diagnostic{{
			RuleID:     contracts.RuleCoverageBelowMinimum,
			File:       "coverage.out",
			Message:    fmt.Sprintf("a coverage floor of %.1f%% is configured but no coverage profile was found", cfg.Minimum),
			Suggestion: "run `go test ./... -coverprofile=coverage.out`, or set contracts.coverage.profile to where yours lands",
		}}
	}
	pct, err := readCoverageProfile(filepath.Join(p.Root, profile))
	if err != nil {
		return []contracts.Diagnostic{{
			RuleID:  contracts.RuleCoverageBelowMinimum,
			File:    profile,
			Message: "coverage profile could not be read: " + err.Error(),
		}}
	}
	if pct >= cfg.Minimum {
		return nil
	}
	return []contracts.Diagnostic{{
		RuleID:   contracts.RuleCoverageBelowMinimum,
		File:     profile,
		Message:  fmt.Sprintf("line coverage is %.1f%%, below the configured floor of %.1f%%", pct, cfg.Minimum),
		Evidence: map[string]string{"actual": fmt.Sprintf("%.2f", pct), "minimum": fmt.Sprintf("%.2f", cfg.Minimum)},
	}}
}

func readCoverageProfile(path string) (float64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	var total, covered int
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<22)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "mode:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		statements, err1 := strconv.Atoi(fields[len(fields)-2])
		count, err2 := strconv.Atoi(fields[len(fields)-1])
		if err1 != nil || err2 != nil {
			continue
		}
		total += statements
		if count > 0 {
			covered += statements
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, err
	}
	if total == 0 {
		return 0, fmt.Errorf("profile records no statements")
	}
	return float64(covered) / float64(total) * 100, nil
}
