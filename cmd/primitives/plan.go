package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func planCmd(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	asJSON, words, ok := parsePlanArgs(args)
	prompt := strings.TrimSpace(strings.Join(words, " "))
	if !ok || prompt == "" {
		fmt.Fprintln(stderr, "usage: primitives plan [--json] <task>...")
		return 2
	}
	plan := c.PlanWork(prompt, c.LoadOrBuildSymbolIndex())
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(plan); err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
		return planExitCode(plan.Status)
	}
	writeWorkPlan(stdout, plan)
	return planExitCode(plan.Status)
}

func parsePlanArgs(args []string) (asJSON bool, words []string, ok bool) {
	for i, a := range args {
		if a == "--" {
			return asJSON, append(words, args[i+1:]...), true
		}
		if a == "--json" {
			if asJSON {
				return false, nil, false
			}
			asJSON = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			return false, nil, false
		}
		words = append(words, a)
	}
	return asJSON, words, true
}

func planExitCode(status primitives.NodeStatus) int {
	if status == primitives.StatusBlocked {
		return 1
	}
	return 0
}

func writeWorkPlan(w io.Writer, plan primitives.WorkPlan) {
	fmt.Fprintf(w, "WORK PLAN [%s]\n", plan.Status)
	writePlanList(w, "WHO (grounded paths)", plan.GroundedPaths)
	writePlanList(w, "WHO (grounded symbols)", plan.GroundedSyms)
	writePlanList(w, "WHO (owning primitives)", plan.Owners)
	writePlanList(w, "WHO (north stars)", plan.NorthStars)
	writePlanConflicts(w, plan.Conflicts)
	writePlanSiblings(w, plan.SiblingSymbols)
	writePlanList(w, "WHERE (twins)", plan.Twins)
	writePlanList(w, "WHERE (docs)", plan.Docs)
	writePlanList(w, "HOW (extra tests)", plan.ExtraTests)
	writePlanManualGates(w, plan.ManualGates)
	writePlanList(w, "WHAT (matched rules)", plan.RelevantRules)
	writePlanDecisions(w, plan.RelevantDecisions)
	writePlanList(w, "HOW (on_change)", plan.OnChange)
	if plan.SplitNudge != nil && plan.SplitNudge.Triggered {
		fmt.Fprintf(w, "\nSPLIT NUDGE: %s\n", plan.SplitNudge.Reason)
	}
	writePlanQuestions(w, plan.Questions)
}

func writePlanList(w io.Writer, title string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s:\n", title)
	for _, it := range items {
		fmt.Fprintf(w, "  - %s\n", it)
	}
}

func writePlanDecisions(w io.Writer, decs []primitives.DecisionHint) {
	if len(decs) == 0 {
		return
	}
	fmt.Fprintln(w, "\nWHAT (matched decisions):")
	for _, d := range decs {
		fmt.Fprintf(w, "  - %s/%s: %s\n", d.Owner, d.ID, d.Decision)
		for _, r := range d.Rejected {
			fmt.Fprintf(w, "      rejected: %s\n", r)
		}
		if d.RevisitIf != "" {
			fmt.Fprintf(w, "      revisit_if: %s\n", d.RevisitIf)
		}
	}
}

func writePlanConflicts(w io.Writer, conflicts []primitives.WorkConflict) {
	if len(conflicts) == 0 {
		return
	}
	fmt.Fprintln(w, "\nWHAT (conflicts & guards):")
	for _, cf := range conflicts {
		fmt.Fprintf(w, "  - [%s/%s] %s: %s\n", cf.Severity, cf.Kind, cf.RuleID, cf.Message)
		if cf.Instead != "" {
			fmt.Fprintf(w, "      instead: %s\n", cf.Instead)
		}
	}
}

func writePlanSiblings(w io.Writer, siblings []primitives.SiblingHint) {
	if len(siblings) == 0 {
		return
	}
	fmt.Fprintln(w, "\nWHO (cross-package sibling symbols):")
	for _, s := range siblings {
		fmt.Fprintf(w, "  - %s -> primitives [%s] (%s)\n", s.Symbol, strings.Join(s.Primitives, ", "), strings.Join(s.Files, ", "))
	}
}

func writePlanManualGates(w io.Writer, gates []primitives.ManualGateNotice) {
	if len(gates) == 0 {
		return
	}
	fmt.Fprintln(w, "\nHOW (manual gates — subjective):")
	for _, g := range gates {
		fmt.Fprintf(w, "  - %s [%s]: %s\n", g.Primitive, g.Surface, g.Instruction)
	}
}

func writePlanQuestions(w io.Writer, qs []primitives.PlanQuestion) {
	if len(qs) == 0 {
		return
	}
	fmt.Fprintln(w, "\nOPEN QUESTIONS:")
	for _, q := range qs {
		fmt.Fprintf(w, "  - [%s] %s\n", q.Dimension, q.Prompt)
		if len(q.Suggestions) > 0 {
			fmt.Fprintf(w, "      options: %s\n", strings.Join(q.Suggestions, " | "))
		}
	}
}

func compileRuleCmd(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	asJSON, primID, words, ok := parseCompileRuleArgs(args)
	english := strings.TrimSpace(strings.Join(words, " "))
	if !ok || english == "" {
		fmt.Fprintln(stderr, "usage: primitives compile-rule [--json] [--primitive <id>] <english>...")
		return 2
	}
	if primID != "" && c.Primitive(primID) == nil {
		fmt.Fprintf(stderr, "primitives: unknown primitive %q\n", primID)
		return 2
	}
	res := c.CompileRule(english, primID, c.LoadOrBuildSymbolIndex())
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
		return 0
	}
	writeCompiledRule(stdout, res)
	return 0
}

func parseCompileRuleArgs(args []string) (asJSON bool, primID string, words []string, ok bool) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--":
			return asJSON, primID, append(words, args[i+1:]...), true
		case args[i] == "--json":
			if asJSON {
				return false, "", nil, false
			}
			asJSON = true
		case strings.HasPrefix(args[i], "--primitive="):
			val := strings.TrimPrefix(args[i], "--primitive=")
			if primID != "" || val == "" || strings.HasPrefix(val, "-") {
				return false, "", nil, false
			}
			primID = val
		case args[i] == "--primitive":
			if primID != "" || i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return false, "", nil, false
			}
			i++
			primID = args[i]
		case strings.HasPrefix(args[i], "-"):
			return false, "", nil, false
		default:
			words = append(words, args[i])
		}
	}
	return asJSON, primID, words, true
}

func writeCompiledRule(w io.Writer, res primitives.CompiledRule) {
	fmt.Fprintf(w, "COMPILED RULE [%s] (%s)\n", res.Status, res.Kind)
	fmt.Fprintf(w, "  reason: %s\n", res.Reason)
	if res.CanonicalCheck != "" {
		fmt.Fprintf(w, "  check:  %s\n", res.CanonicalCheck)
	}
	if res.VerifiedOnLive {
		fmt.Fprintln(w, "  live:   verified clean against current tree")
	}
	for _, f := range res.LiveFindings {
		fmt.Fprintf(w, "  finding: %s\n", f)
	}
	if res.SuggestedYAML != "" {
		fmt.Fprintf(w, "\nSuggested YAML:\n%s\n", res.SuggestedYAML)
	}
	writePlanQuestions(w, res.Questions)
}
