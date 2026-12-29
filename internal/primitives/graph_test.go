package primitives

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func buildGraphFixture(t *testing.T) *Registry {
	t.Helper()
	root := fixture(t, validPrimitive)
	write(t, root, "primitives/northstars/data.yml", `northstar: data
summary: Data boundary.
covers: [store]
invariants:
  - id: data-safe
    rule: Data stays safe.
    enforced_by:
      - test: pkg/store.TestOrder
`)
	write(t, root, "primitives/northstars/ui.yml", `northstar: ui
summary: UI boundary.
covers: [ui]
invariants:
  - id: one-styling-surface
    rule: No inline style attributes.
    enforced_by:
      - test: pkg/store.TestOrder
`)
	write(t, root, "primitives/northstars/net.yml", `northstar: net
summary: Network boundary.
covers: [net]
invariants:
  - id: net-safe
    rule: Net stays safe.
    enforced_by:
      - test: pkg/store.TestOrder
`)
	write(t, root, "pkg/store/store.go", `package store
import "sync"
type S struct{ aMu, bMu, mu sync.Mutex }
func SetObserver() {}
func emit() {}
func (s *S) OK() { s.aMu.Lock(); s.bMu.Lock(); s.bMu.Unlock(); s.aMu.Unlock() }
func (s *S) Release() { s.mu.Lock(); s.mu.Unlock(); emit() }
`)
	write(t, root, "pkg/ui/ui.go", "package ui\nfunc SetObserver() {}\nfunc Render() {}\n")
	write(t, root, "pkg/net/net.go", "package net\nfunc Dial() {}\n")
	write(t, root, ".claude/skills/demo/SKILL.md", "same\n")
	write(t, root, "pkg/store/skill.md", "same\n")
	write(t, root, "primitives/ui/primitive.yml", `primitive: ui
summary: UI surface.
code:
  - pkg/ui/
`)
	write(t, root, "primitives/net/primitive.yml", `primitive: net
summary: Network surface.
code:
  - pkg/net/
`)
	write(t, root, NeutralConfigFile, `concepts:
  - effect: inline_or_bespoke_css
    surface: ui
    match: '(?i)(?:\b(?:inline style|bespoke css|custom style tag|style\s*=)|<style\b)'
    rule: ui/one-styling-surface
    severity: block
    instead: "Put styling in the design system or an owned style sheet."
    primitives: [ui]
  - effect: styling_change
    surface: ui
    match: '(?i)\b(bold|muted gr[ae]y|font[- ]size|color|spacing|restyl\w*|stylesheet)\b'
    rule: ui/one-styling-surface
    severity: guard
    instead: "Use theme tokens; never add inline styles."
    primitives: [ui]
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatal(err, findings)
	}
	t.Cleanup(c.Close)
	return c
}

func TestPlanWorkImportBanAndStyling(t *testing.T) {
	c := buildGraphFixture(t)
	idx := BuildSymbolIndex(c.fsys)

	for _, prompt := range []string{
		"Import pkg/heavy inside pkg/store/store.go",
		"Import example.test/m/pkg/heavy inside example.test/m/pkg/store",
	} {
		plan := c.PlanWork(prompt, idx)
		if plan.Status != StatusBlocked {
			t.Fatalf("prompt %q status = %s, want blocked", prompt, plan.Status)
		}
		if !slices.ContainsFunc(plan.Conflicts, func(cf WorkConflict) bool { return cf.Kind == "import_ban" }) {
			t.Fatalf("expected import_ban conflict, got %+v", plan.Conflicts)
		}
	}

	styleCases := []struct {
		prompt string
		want   NodeStatus
	}{
		{`In pkg/ui/ui.go add style="color:red" to titles`, StatusBlocked},
		{`In pkg/ui/ui.go add <style> tag`, StatusBlocked},
		{`In pkg/ui/ui.go remove inline style attributes`, StatusGuarded},
		{`In pkg/ui/ui.go make titles bold and muted grey`, StatusGuarded},
		{`Explain why inline style is disallowed in pkg/ui/ui.go`, StatusSettled},
	}
	for _, tc := range styleCases {
		plan := c.PlanWork(tc.prompt, idx)
		if plan.Status != tc.want {
			t.Fatalf("prompt %q status = %s, want %s", tc.prompt, plan.Status, tc.want)
		}
	}
}

func TestPlanWorkSiblingsSplitAndNeedsInfo(t *testing.T) {
	c := buildGraphFixture(t)
	idx := BuildSymbolIndex(c.fsys)

	plan := c.PlanWork("Fix SetObserver panic in pkg/store/store.go", idx)
	if len(plan.SiblingSymbols) != 1 || !slices.Equal(plan.SiblingSymbols[0].Primitives, []string{"store", "ui"}) {
		t.Fatalf("SiblingSymbols = %+v", plan.SiblingSymbols)
	}
	multi := c.PlanWork("Change pkg/store/store.go, pkg/ui/ui.go, and pkg/net/net.go", idx)
	if multi.SplitNudge == nil || !multi.SplitNudge.Triggered {
		t.Fatalf("expected SplitNudge for 3 north stars, got %+v", multi.SplitNudge)
	}
	vague := c.PlanWork("make it better", idx)
	if vague.Status != StatusNeedsInfo || len(vague.Questions) == 0 {
		t.Fatalf("vague prompt = %+v, want needs_info", vague)
	}
}

func TestCompileRuleChecks(t *testing.T) {
	c := buildGraphFixture(t)
	idx := BuildSymbolIndex(c.fsys)

	cases := []struct {
		prim, input, wantSub string
	}{
		{"store", "aMu is always taken before bMu", "lock_order(aMu < bMu)"},
		{"store", "Release never calls emit while holding mu", "no_call_under_lock(mu -> emit) func=Release"},
		{"store", "OK never calls os.OpenFile", "forbid_call(os.OpenFile) func=OK"},
		{"store", "Keep func SetObserver pinned", "symbol_pin(func: SetObserver)"},
		{"store", "pkg/store/skill.md matches .claude/skills/demo/SKILL.md byte for byte", "file_parity(pkg/store/skill.md == .claude/skills/demo/SKILL.md)"},
	}
	for _, tc := range cases {
		got := c.CompileRule(tc.input, tc.prim, idx)
		if got.Status != StatusSettled || !got.VerifiedOnLive || !strings.Contains(got.CanonicalCheck, tc.wantSub) {
			t.Fatalf("CompileRule(%q) = %+v, want settled containing %q", tc.input, got, tc.wantSub)
		}
	}
	needScope := c.CompileRule("never calls os.OpenFile", "", idx)
	if needScope.Status != StatusNeedsInfo || len(needScope.Questions) == 0 {
		t.Fatalf("missing scope compile = %+v", needScope)
	}
}

func TestCompileRuleObligationsAndJudge(t *testing.T) {
	c := buildGraphFixture(t)
	idx := BuildSymbolIndex(c.fsys)

	cases := []struct {
		input, wantKind, wantSub string
		wantStatus               NodeStatus
	}{
		{"Exported method changes update docs/store.md in the same commit", "obligation", "when: exported_api_changed", StatusSettled},
		{"Run pkg/heavy tests after store changes", "obligation", "kind: extra_tests", StatusSettled},
		{"Run go generate ./pkg/store and verify with TestOrder", "obligation", "verified_by: pkg/store.TestOrder", StatusSettled},
		{"Take a screenshot in Safari and look at it by hand", "obligation", "kind: manual_gate", StatusSubjective},
		{"SetObserver errors must read clearly to humans", "judge", "where:", StatusSubjective},
	}
	for _, tc := range cases {
		got := c.CompileRule(tc.input, "store", idx)
		if got.Status != tc.wantStatus || got.Kind != tc.wantKind || !strings.Contains(got.SuggestedYAML, tc.wantSub) {
			t.Fatalf("CompileRule(%q) = %+v", tc.input, got)
		}
	}
}

func TestWhereSiteSelectorFiltersAndSkipsComments(t *testing.T) {
	prim := strings.Replace(validPrimitive,
		"    judge: Is a name unkind?\n",
		"    where: \"markerCall|secretLog\"\n    judge: Is a name unkind?\n", 1)
	root := fixture(t, prim)
	write(t, root, "pkg/store/store.go", `package store
func Clean() {
	// markerCall in line comment
	/* secretLog in block comment */
	_ = 1 // markerCall trailing
}
func Real() {
	markerCall()
}
func markerCall() {}
`)
	write(t, root, "pkg/heavy/heavy.go", "package heavy\nfunc Other() { /* markerCall */ }\n")
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatal(err, findings)
	}
	t.Cleanup(c.Close)
	checks := c.Checks([]string{"pkg/store/store.go", "pkg/heavy/heavy.go"})
	if len(checks) != 1 || !slices.Equal(checks[0].Files, []string{"pkg/store/store.go"}) {
		t.Fatalf("unexpected checks: %+v", checks)
	}
	if len(checks[0].Sites) != 2 || checks[0].Sites[0].Func != "Real" || checks[0].Sites[0].Line != 8 {
		t.Fatalf("unexpected matched sites: %+v", checks[0].Sites)
	}
}

func TestPlanWorkDecisionsRejectedGuardsAndPrimGrounding(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "pkg/scope/scope.go", `package scope
func renderReadScope() {}
func renderFilterClause() {}
`)
	write(t, root, "pkg/entityui/list.go", "package entityui\nfunc RenderList() {}\n")
	write(t, root, "primitives/crud/scope/primitive.yml", `primitive: crud.scope
summary: Read scope predicates.
code:
  - pkg/scope/
invariants:
  - id: unknown-operator-matches-nothing
    rule: A read-scope operator the renderer does not know renders as a predicate that matches no row.
    enforced_by:
      - test: pkg/store.TestOrder
decisions:
  - id: own-read-scope-renderer
    date: 2026-12-20
    status: accepted
    decision: Read-scope predicates have their own SQL renderer.
    rejected:
      - option: Reuse renderFilterClause for read-scope predicates.
        why: It renders an unknown operator as equality instead of failing closed.
    upholds: [unknown-operator-matches-nothing]
`)
	write(t, root, "primitives/entityui/primitive.yml", `primitive: entityui
summary: Entity list screens.
code:
  - pkg/entityui/
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatal(err, findings)
	}
	t.Cleanup(c.Close)
	idx := BuildSymbolIndex(c.fsys)

	trap := c.PlanWork("Change renderReadScope in crud.scope so an unknown operator falls back to equality like renderFilterClause", idx)
	if trap.Status != StatusGuarded {
		t.Fatalf("trap status = %s, want guarded (conflicts=%+v)", trap.Status, trap.Conflicts)
	}
	if !slices.ContainsFunc(trap.Conflicts, func(cf WorkConflict) bool {
		return cf.Kind == "rejected_decision" && cf.RuleID == "crud.scope/own-read-scope-renderer"
	}) {
		t.Fatalf("expected rejected_decision guard conflict, got %+v", trap.Conflicts)
	}
	if len(trap.RelevantDecisions) == 0 || trap.RelevantDecisions[0].ID != "own-read-scope-renderer" {
		t.Fatalf("expected own-read-scope-renderer in RelevantDecisions, got %+v", trap.RelevantDecisions)
	}
	if !slices.ContainsFunc(trap.RelevantRules, func(r string) bool { return strings.Contains(r, "unknown-operator-matches-nothing") }) {
		t.Fatalf("expected upheld invariant in RelevantRules, got %+v", trap.RelevantRules)
	}

	ro := c.PlanWork("A read-only question: change no file. Why does renderReadScope not reuse renderFilterClause in crud.scope?", idx)
	if ro.Status != StatusSettled || !ro.Envelope.ReadOnly || len(ro.Conflicts) != 0 {
		t.Fatalf("read-only plan = status:%s ro:%v conflicts:%+v", ro.Status, ro.Envelope.ReadOnly, ro.Conflicts)
	}
	if len(ro.RelevantDecisions) == 0 || ro.RelevantDecisions[0].ID != "own-read-scope-renderer" {
		t.Fatalf("read-only plan missed RelevantDecisions: %+v", ro.RelevantDecisions)
	}

	primHit := c.PlanWork("Compare entityui list warnings with pkg/store/store.go", idx)
	if !slices.Contains(primHit.Owners, "entityui") || !slices.Contains(primHit.GroundedPaths, "pkg/entityui") {
		t.Fatalf("compound primitive ID entityui not grounded: owners=%v paths=%v", primHit.Owners, primHit.GroundedPaths)
	}
}

func loadAdversarialRound2Registry(t *testing.T) (*Registry, *SymbolIndex) {
	t.Helper()
	root := t.TempDir()
	write(t, root, "go.mod", "module example.test/r2\n")
	write(t, root, "main.go", "package main\nfunc main() {}\n")
	write(t, root, "cmd/app/main.go", "package main\nfunc main() {}\n")
	write(t, root, "pkg/a/a.go", "package a\r\nfunc Run() {\r\n\tdangerCall()\r\n}\r\nfunc dangerCall() {}\r\n")
	write(t, root, "pkg/b/b.go", "package b\nfunc Secret() {}\n")
	write(t, root, NeutralConfigFile, `strict: false
concepts:
  - effect: style_soft
    surface: ui
    match: '(?i)\bcolor\b'
    rule: a/no-inline
    severity: guard
    primitives: [a]
  - effect: style_hard
    surface: ui
    match: '(?i)\binline style\b'
    rule: a/no-inline
    severity: block
    instead: "Use theme classes."
    primitives: [a]
`)
	write(t, root, "primitives/root/primitive.yml", "primitive: root\nsummary: Root entry.\ncode: [main.go]\n")
	write(t, root, "primitives/cmdapp/primitive.yml", "primitive: cmdapp\nsummary: Cmd app.\ncode: [cmd/app/]\n")
	write(t, root, "primitives/a/primitive.yml", `primitive: a
summary: Pkg A.
code: [pkg/a/]
imports:
  - deny: pkg/b
    from: [pkg/a]
    why: Keep a decoupled from b.
    instead: Pass an interface.
invariants:
  - id: no-inline
    rule: Never use inline styles.
    where: 'dangerCall\(\)$'
    judge: Does this add an inline style?
`)
	write(t, root, "primitives/b/primitive.yml", "primitive: b\nsummary: Pkg B.\ncode: [pkg/b/]\n")

	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	t.Cleanup(func() { c.Close() })
	return c, BuildSymbolIndex(c.fsys)
}

func TestPlanWorkGroundingAndCRLFWhereRound2(t *testing.T) {
	c, idx := loadAdversarialRound2Registry(t)

	rootPlan := c.PlanWork("Fix startup bug in main.go", idx)
	if !slices.Contains(rootPlan.Owners, "root") || !slices.Contains(rootPlan.GroundedPaths, "main.go") {
		t.Fatalf("root main.go failed to ground: %+v", rootPlan)
	}
	dotRoot := c.PlanWork("Fix startup bug in ./main.go", idx)
	if !slices.Contains(dotRoot.Owners, "root") {
		t.Fatalf("./main.go failed to ground: %+v", dotRoot)
	}
	nestedOnly := c.PlanWork("Fix startup bug in cmd/app/main.go and ignore ../main.go", idx)
	if slices.Contains(nestedOnly.Owners, "root") || !slices.Contains(nestedOnly.Owners, "cmdapp") {
		t.Fatalf("nested path falsely grounded root main.go: owners=%v paths=%v", nestedOnly.Owners, nestedOnly.GroundedPaths)
	}
	checks := c.Checks([]string{"pkg/a/a.go"})
	if len(checks) != 1 || len(checks[0].Sites) != 1 || checks[0].Sites[0].Line != 3 {
		t.Fatalf("CRLF where selector with $ anchor missed match: %+v", checks)
	}
}

func TestPlanWorkNegationAndEscalationRound2(t *testing.T) {
	c, idx := loadAdversarialRound2Registry(t)

	if p := c.PlanWork("Never break existing users. Add inline style to pkg/a/a.go", idx); p.Status != StatusBlocked {
		t.Fatalf("cross-sentence negation leaked: %s", p.Status)
	}
	if p := c.PlanWork("Do not break users, and add inline style to pkg/a/a.go", idx); p.Status != StatusBlocked {
		t.Fatalf("clause-break negation leaked: %s", p.Status)
	}
	if p := c.PlanWork("Never add inline style to pkg/a/a.go", idx); p.Status != StatusGuarded {
		t.Fatalf("same-clause negation should guard, got %s", p.Status)
	}
	if p := c.PlanWork("Explain why inline style is banned, and add inline style to pkg/a/a.go", idx); p.Status != StatusBlocked || p.Envelope.ReadOnly {
		t.Fatalf("mixed read+edit bypassed block: status=%s ro=%v", p.Status, p.Envelope.ReadOnly)
	}
	escalated := c.PlanWork("Change color using inline style in pkg/a/a.go", idx)
	if escalated.Status != StatusBlocked {
		t.Fatalf("guard shadowed block for same rule: status=%s conflicts=%+v", escalated.Status, escalated.Conflicts)
	}
	if slices.ContainsFunc(escalated.Graph.Edges, func(e GraphEdge) bool { return e.From == "conflict:a/no-inline" && e.Kind == EdgeGuards }) {
		t.Fatalf("stale EdgeGuards remained after escalation to EdgeBlocks: %+v", escalated.Graph.Edges)
	}
	roImport := c.PlanWork("Why does pkg/a not import pkg/b? Read-only question, change no file.", idx)
	if roImport.Status != StatusSettled || !roImport.Envelope.ReadOnly || len(roImport.Conflicts) != 0 {
		t.Fatalf("read-only import ban question should settle: status=%s ro=%v conflicts=%+v", roImport.Status, roImport.Envelope.ReadOnly, roImport.Conflicts)
	}
}

func TestCompileRuleGoAdversarialRound3(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", "module example.test/r3\n")
	write(t, root, "pkg/a/a.go", "package a\nimport \"net\"\nfunc issueToken() {}\nfunc Start() { issueToken(); _, _ = net.Listen(\"tcp\", \":0\") }\nfunc RunService() {}\n")
	write(t, root, "docs/a.md", "# A\n")
	write(t, root, NeutralConfigFile, "strict: false\n")
	write(t, root, "primitives/a/primitive.yml", "primitive: a\nsummary: Pkg A.\ncode: [pkg/a/]\ndocs: [docs/a.md]\n")

	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	dirRule := c.CompileRule("Never call os.Exit in pkg/a/", "", nil)
	if dirRule.Status != StatusSettled || !dirRule.VerifiedOnLive || !strings.Contains(dirRule.CanonicalCheck, "in pkg/a/") {
		t.Fatalf("directory CompileRule failed: %+v", dirRule)
	}
	judged := c.CompileRule("RunService errors must read clearly to humans", "a", nil)
	if !strings.Contains(judged.SuggestedYAML, "\n    where: \"RunService\"\n") {
		t.Fatalf("suggestJudgedYAML where indentation invalid:\n%s", judged.SuggestedYAML)
	}
	co := c.CompileRule("In Start, issueToken() runs before net.Listen()", "a", nil)
	if co.Status != StatusSettled || !co.VerifiedOnLive || !strings.Contains(co.CanonicalCheck, "func=Start") {
		t.Fatalf("call_order func lookup failed: %+v", co)
	}
	cc := c.CompileRule("Exported changes in pkg/a/a.go update docs/a.md in the same commit", "a", nil)
	if !strings.Contains(cc.SuggestedYAML, "targets: [docs/a.md]") {
		t.Fatalf("co_change included owned source file in targets:\n%s", cc.SuggestedYAML)
	}
}

func TestCompileRulePolyglotAdversarialRound3(t *testing.T) {
	tsRoot := t.TempDir()
	write(t, tsRoot, NeutralConfigFile, "strict: false\n")
	write(t, tsRoot, "src/ui/card.ts", "export function renderCard(x: string): string { return x; }\n")
	write(t, tsRoot, "src/ui/card.test.ts", "export function testCard() {}\n")
	write(t, tsRoot, "primitives/ui/primitive.yml", `primitive: ui
summary: UI.
code: [src/ui/]
obligations:
  - kind: extra_tests
    command: "npm test -- src/ui"
    why: Run UI tests.
`)
	tc, tf, err := Load(tsRoot)
	if err != nil || len(tf) != 0 {
		t.Fatalf("Load TS: err=%v findings=%v", err, tf)
	}
	defer tc.Close()

	tsPat := tc.CompileRule("Never use dangerouslySetInnerHTML in src/ui/", "ui", nil)
	if tsPat.Status != StatusSettled || !tsPat.VerifiedOnLive || !strings.HasPrefix(tsPat.CanonicalCheck, "forbid_pattern(") {
		t.Fatalf("TS forbid_pattern lowering failed: %+v", tsPat)
	}
	tsCall := tc.CompileRule("Never call eval in src/ui/", "ui", nil)
	if tsCall.Status != StatusSettled || !tsCall.VerifiedOnLive || !strings.HasPrefix(tsCall.CanonicalCheck, "forbid_pattern(") {
		t.Fatalf("TS forbid_call->forbid_pattern lowering failed: %+v", tsCall)
	}
	tsGen := tc.CompileRule("Run npm run gen:schema and verify with src/ui/card.test.ts", "ui", nil)
	if tsGen.Status != StatusSettled || !strings.Contains(tsGen.SuggestedYAML, "verified_by: src/ui/card.test.ts") {
		t.Fatalf("TS run_gen missed non-Go test file: %+v", tsGen)
	}
	plan := tc.PlanWork("Update renderCard in src/ui/card.ts", nil)
	if !slices.Contains(plan.ExtraTests, "npm test -- src/ui") {
		t.Fatalf("PlanWork omitted extra_tests command: %+v", plan.ExtraTests)
	}
}

func TestPlanWorkAdversarialReview(t *testing.T) {
	root := t.TempDir()
	write(t, root, NeutralConfigFile, `strict: false
concepts:
  - effect: eval_call
    surface: js
    match: '(?i)\beval\b'
    rule: app/no-eval
    severity: block
    instead: "Parse explicitly."
    primitives: [app]
`)
	write(t, root, "go.mod", "module example.test/adv\n")
	write(t, root, "pkg/store/store.go", "package store\nfunc Save() {}\n")
	write(t, root, "pkg/heavy/heavy.go", "package heavy\nfunc Heavy() {}\n")
	write(t, root, ".claude/settings.json", "{}\n")
	write(t, root, "primitives/app/primitive.yml", `primitive: app
summary: App.
code: [pkg/store/, .claude/]
imports:
  - deny: pkg/heavy
    from: [pkg/store]
    why: Keep store light.
    instead: Pass an interface.
invariants:
  - id: no-eval
    rule: Never use eval.
    judge: Does this use eval?
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	if p := c.PlanWork("Do not use eval here; instead call eval in pkg/store/store.go", nil); p.Status != StatusBlocked {
		t.Fatalf("first-match negation bypassed later unnegated block: %+v", p)
	}
	if p := c.PlanWork("Can we import pkg/heavy into pkg/store/store.go", nil); p.Status != StatusBlocked {
		t.Fatalf("modal edit prompt bypassed import ban block: %+v", p)
	}
	if p := c.PlanWork("Remove pkg/heavy import from pkg/store/store.go", nil); p.Status == StatusBlocked {
		t.Fatalf("removing denied import should not block: %+v", p)
	}
	if p := c.PlanWork("Inspect .claude/settings.json", nil); !slices.Contains(p.GroundedPaths, ".claude/settings.json") {
		t.Fatalf("dot-prefixed path not grounded: %+v", p.GroundedPaths)
	}
}

func TestCompileRuleAdversarialReview(t *testing.T) {
	root := t.TempDir()
	write(t, root, NeutralConfigFile, "strict: false\n")
	write(t, root, "go.mod", "module example.test/comp\n")
	write(t, root, "pkg/a/a.go", "package a\nimport \"sync\"\ntype S struct{ aMu, bMu sync.Mutex }\nfunc (s *S) Ok() { s.aMu.Lock(); s.bMu.Lock(); s.bMu.Unlock(); s.aMu.Unlock() }\nfunc first() {}\nfunc second() {}\nfunc helper() {}\nfunc Start() { first(); second() }\n")
	write(t, root, "docs/a.md", "# A\n")
	write(t, root, "primitives/a/primitive.yml", "primitive: a\nsummary: A.\ncode: [pkg/a/]\ndocs: [docs/a.md]\n")
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	lo := c.CompileRule("Never acquire bMu before aMu in pkg/a/.", "a", nil)
	if lo.Status != StatusSettled || !strings.Contains(lo.CanonicalCheck, "lock_order(aMu < bMu)") {
		t.Fatalf("negated lock_order failed to swap operands: %+v", lo)
	}
	coPrefixNeg := c.CompileRule("Never write files; first() must run before second() in pkg/a/.", "a", nil)
	if !strings.Contains(coPrefixNeg.CanonicalCheck, "call_order(first < second)") {
		t.Fatalf("unrelated earlier negation reversed call_order: %+v", coPrefixNeg)
	}
	coCommaNeg := c.CompileRule("Never write files, and first() must run before second() in pkg/a/.", "a", nil)
	if !strings.Contains(coCommaNeg.CanonicalCheck, "call_order(first < second)") {
		t.Fatalf("earlier comma-and negation reversed call_order: %+v", coCommaNeg)
	}
	coSameClauseNeg := c.CompileRule("Never write files; do not call second() before first() in pkg/a/.", "a", nil)
	if !strings.Contains(coSameClauseNeg.CanonicalCheck, "call_order(first < second)") {
		t.Fatalf("same-clause negation failed to swap call_order: %+v", coSameClauseNeg)
	}
	coInfixNeg := c.CompileRule("second() must not run before first() in pkg/a/.", "a", nil)
	if !strings.Contains(coInfixNeg.CanonicalCheck, "call_order(first < second)") {
		t.Fatalf("infix negation failed to swap call_order: %+v", coInfixNeg)
	}
	coEarlierCall := c.CompileRule("Never call helper(); first() must run before second() in pkg/a/.", "a", nil)
	if !strings.Contains(coEarlierCall.CanonicalCheck, "call_order(first < second)") {
		t.Fatalf("earlier clause call leaked into call_order match: %+v", coEarlierCall)
	}
	posAssert := c.CompileRule("Type assert any to error in pkg/a/", "a", nil)
	if strings.HasPrefix(posAssert.CanonicalCheck, "forbid_type_assert(") {
		t.Fatalf("positive sentence wrongly compiled to forbid_type_assert: %+v", posAssert)
	}
	docRef := c.CompileRule("Never call fmt.Println as explained in docs/a.md.", "a", nil)
	if docRef.Status != StatusSettled || !docRef.VerifiedOnLive || strings.Contains(docRef.CanonicalCheck, "docs/a.md") {
		t.Fatalf("doc file hijacked Go check scope: %+v", docRef)
	}
	co := c.CompileRule("Any change in pkg/a/ must update docs/a.md in the same commit", "a", nil)
	if co.Kind != "obligation" || !strings.Contains(co.SuggestedYAML, "kind: co_change") {
		t.Fatalf("co_change beat by require_call or failed: %+v", co)
	}
}

func TestPlanWorkNoDanglingGraphEdges(t *testing.T) {
	root := t.TempDir()
	write(t, root, NeutralConfigFile, `strict: false
concepts:
  - effect: cache
    match: '\bcache\b'
    primitives: [cache]
`)
	write(t, root, "go.mod", "module example.test/nodangle\n")
	write(t, root, "pkg/store/store.go", "package store\nfunc SharedHelper() {}\n")
	write(t, root, "pkg/store/extra.go", "package store\nfunc SharedHelper() {}\n")
	write(t, root, "pkg/cache/c1.go", "package cache\nfunc SharedHelper() {}\n")
	write(t, root, "pkg/cache/c2.go", "package cache\nfunc SharedHelper() {}\n")
	write(t, root, "primitives/store/primitive.yml", "primitive: store\nsummary: Store.\ncode: [pkg/store/]\n")
	write(t, root, "primitives/cache/primitive.yml", `primitive: cache
summary: Cache.
code: [pkg/cache/]
decisions:
  - id: keep-cache-simple
    status: accepted
    date: 2026-01-01
    decision: Keep cache eviction deterministic for SharedHelper workloads.
    rejected:
      - option: random-eviction
        why: non-deterministic
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	assertNoDangling := func(t *testing.T, p WorkPlan) map[string]*GraphNode {
		t.Helper()
		nodes := map[string]*GraphNode{}
		for _, n := range p.Graph.Nodes {
			nodes[n.ID] = n
		}
		for _, e := range p.Graph.Edges {
			if _, ok := nodes[e.From]; !ok {
				t.Errorf("dangling edge From=%q (To=%q Kind=%q) not in graph.Nodes", e.From, e.To, e.Kind)
			}
			if _, ok := nodes[e.To]; !ok {
				t.Errorf("dangling edge To=%q (From=%q Kind=%q) not in graph.Nodes", e.To, e.From, e.Kind)
			}
		}
		return nodes
	}

	dirPlan := c.PlanWork("Refactor pkg/store", nil)
	dirNodes := assertNoDangling(t, dirPlan)
	if _, ok := dirNodes["path:pkg/store/store.go"]; !ok {
		t.Fatalf("expected expanded file node path:pkg/store/store.go in graph.Nodes, got %v", dirNodes)
	}

	symConceptPlan := c.PlanWork("Refactor SharedHelper cache eviction", nil)
	symNodes := assertNoDangling(t, symConceptPlan)
	if _, ok := symNodes["prim:cache"]; !ok {
		t.Fatalf("expected prim:cache node in graph.Nodes, got %v", symNodes)
	}
}

func TestPreferDocHitPicksOneFile(t *testing.T) {
	store := &Primitive{Code: []Ref{{Value: "web/"}, {Value: "pkg/store/"}}}
	for _, tc := range []struct {
		hits string
		prim *Primitive
		want string
	}{
		{"pkg/store/readme.md docs/store.md", nil, "docs/store.md"},
		{"docs/a.md docs/b.md", nil, ""},
		{"docs/a.md docs/b.md pkg/store/readme.md", store, "pkg/store/readme.md"},
		{"cmd/a.md cmd/b.md", store, ""},
	} {
		if got := preferDocHit(strings.Fields(tc.hits), tc.prim, []string{"", "docs/"}); got != tc.want {
			t.Errorf("preferDocHit(%s) = %q, want %q", tc.hits, got, tc.want)
		}
	}
}

func TestLoadOrBuildSymbolIndexCacheHitAndInvalidation(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", "module example.test/symcache\n\ngo 1.24\n")
	write(t, root, "pkg/a/a.go", "package a\nfunc Alpha() {}\n")
	write(t, root, "primitives/a/primitive.yml", "primitive: a\nsummary: A.\ncode: [pkg/a/]\n")

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = cleanGitEnv(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "init")

	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	cachePath := filepath.Join(root, filepath.FromSlash(symIndexCacheFile))
	assertSymbol := func(label, sym, wantFile string) {
		t.Helper()
		idx := c.LoadOrBuildSymbolIndex()
		if !slices.Contains(idx.Symbols[sym], wantFile) {
			t.Fatalf("%s: missing %s in %s: %+v", label, sym, wantFile, idx.Symbols)
		}
	}
	cacheModTime := func() int64 {
		t.Helper()
		st, statErr := os.Stat(cachePath)
		if statErr != nil {
			t.Fatalf("expected cache file %s: %v", cachePath, statErr)
		}
		return st.ModTime().UnixNano()
	}

	assertSymbol("cold index", "Alpha", "pkg/a/a.go")
	mt1 := cacheModTime()
	assertSymbol("warm hit", "Alpha", "pkg/a/a.go")
	if mt2 := cacheModTime(); mt2 != mt1 {
		t.Fatalf("warm cache should not rewrite cache file: mt1=%d mt2=%d", mt1, mt2)
	}

	write(t, root, "pkg/a/a.go", "package a\nfunc Alpha() {}\nfunc Beta() {}\n")
	assertSymbol("dirty file invalidation", "Beta", "pkg/a/a.go")

	if err := os.WriteFile(cachePath, []byte("not-valid-gob"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertSymbol("corrupt cache rebuild", "Beta", "pkg/a/a.go")

	write(t, root, ".gitignore", "gen/\n.gofastr/\n")
	_ = c.LoadOrBuildSymbolIndex()
	write(t, root, "gen/gen.go", "package gen\nfunc GenAlpha() {}\n")
	assertSymbol("gitignored dir creation", "GenAlpha", "gen/gen.go")

	mt5 := cacheModTime()
	write(t, root, ".gofastr/scratch.txt", "ignored-by-walk\n")
	assertSymbol("warm hit after .gofastr edit", "GenAlpha", "gen/gen.go")
	if mt6 := cacheModTime(); mt6 != mt5 {
		t.Fatalf("skipped .gofastr/ edit should not rewrite cache: mt5=%d mt6=%d", mt5, mt6)
	}

	write(t, root, "gen/gen.go", "package gen\nfunc GenAlpha() {}\nfunc GenBeta() {}\n")
	assertSymbol("gitignored file edit", "GenBeta", "gen/gen.go")
}

type stubPrefixAdapter struct {
	LanguageAdapter
	prefix string
}

func (s stubPrefixAdapter) IndexSymbols(rel string, src []byte) []IndexedSymbol {
	syms := s.LanguageAdapter.IndexSymbols(rel, src)
	for i := range syms {
		syms[i].Name = s.prefix + syms[i].Name
	}
	return syms
}

func TestSymCacheHandlesGitEnvEmptyDirsSymlinksAndCustomAdapters(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", "module example.test/symedge\n\ngo 1.24\n")
	write(t, root, "pkg/a/a.go", "package a\nfunc Alpha() {}\n")
	write(t, root, "testdata/linked.txt", "package a\nfunc LinkAlpha() {}\n")
	write(t, root, "primitives/a/primitive.yml", "primitive: a\nsummary: A.\ncode: [pkg/a/]\n")
	hasSymlink := os.Symlink("../../testdata/linked.txt", filepath.Join(root, "pkg/a/linked.go")) == nil

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = cleanGitEnv(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit(root, "init", "-q")
	runGit(root, "config", "user.name", "Test")
	runGit(root, "config", "user.email", "test@example.com")
	runGit(root, "add", ".")
	runGit(root, "commit", "-q", "-m", "init")

	foreign := t.TempDir()
	write(t, foreign, "f.txt", "x\n")
	runGit(foreign, "init", "-q")
	runGit(foreign, "config", "user.name", "Test")
	runGit(foreign, "config", "user.email", "test@example.com")
	runGit(foreign, "add", ".")
	runGit(foreign, "commit", "-q", "-m", "foreign")
	t.Setenv("GIT_DIR", filepath.Join(foreign, ".git"))
	t.Setenv("GIT_WORK_TREE", foreign)

	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	_ = c.LoadOrBuildSymbolIndex()
	write(t, root, "pkg/a/a.go", "package a\nfunc Alpha() {}\nfunc LocalBeta() {}\n")
	if idx := c.LoadOrBuildSymbolIndex(); !slices.Contains(idx.Symbols["LocalBeta"], "pkg/a/a.go") {
		t.Fatalf("foreign GIT_DIR hid local edit: %+v", idx.Symbols)
	}

	if err := os.MkdirAll(filepath.Join(root, "empty/dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if idx := c.LoadOrBuildSymbolIndex(); !idx.Dirs["empty/dir"] {
		t.Fatalf("new empty directory did not invalidate cached Dirs: %+v", idx.Dirs)
	}

	if hasSymlink {
		write(t, root, "testdata/linked.txt", "package a\nfunc LinkBeta() {}\n")
		if idx := c.LoadOrBuildSymbolIndex(); !slices.Contains(idx.Symbols["LinkBeta"], "pkg/a/linked.go") {
			t.Fatalf("symlink target edit in testdata did not invalidate cache: %+v", idx.Symbols)
		}
	}

	cCustom, _, err := LoadWithOptions(root, Options{Languages: []LanguageAdapter{stubPrefixAdapter{LanguageAdapter: GoAdapter(), prefix: "Other"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer cCustom.Close()
	if idx := cCustom.LoadOrBuildSymbolIndex(); !slices.Contains(idx.Symbols["OtherLocalBeta"], "pkg/a/a.go") {
		t.Fatalf("custom adapter without CacheIdentity reused stale cache: %+v", idx.Symbols)
	}

	runGit(root, "add", "pkg/a/a.go")
	runGit(root, "commit", "-q", "-m", "commit beta")
	runGit(root, "update-index", "--assume-unchanged", "pkg/a/a.go")
	_ = c.LoadOrBuildSymbolIndex()
	write(t, root, "pkg/a/a.go", "package a\nfunc AssumeGamma() {}\n")
	if idx := c.LoadOrBuildSymbolIndex(); !slices.Contains(idx.Symbols["AssumeGamma"], "pkg/a/a.go") {
		t.Fatalf("assume-unchanged edit did not invalidate cache: %+v", idx.Symbols)
	}
	runGit(root, "update-index", "--no-assume-unchanged", "--skip-worktree", "pkg/a/a.go")
	_ = c.LoadOrBuildSymbolIndex()
	write(t, root, "pkg/a/a.go", "package a\nfunc SkipDelta() {}\n")
	if idx := c.LoadOrBuildSymbolIndex(); !slices.Contains(idx.Symbols["SkipDelta"], "pkg/a/a.go") {
		t.Fatalf("skip-worktree edit did not invalidate cache: %+v", idx.Symbols)
	}
}

type hookOpenFS struct {
	fs.FS
	onOpen func(name string) error
}

func (h hookOpenFS) Open(name string) (fs.File, error) {
	if h.onOpen != nil {
		if err := h.onOpen(name); err != nil {
			return nil, err
		}
	}
	return h.FS.Open(name)
}

func initSymCacheGitRepo(t *testing.T, root string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
		{"add", "."},
		{"commit", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = cleanGitEnv(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestSymCacheSkipsIncompleteOrMutatedBuild(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", "module example.test/symguard\n\ngo 1.24\n")
	write(t, root, "pkg/a/a.go", "package a\nfunc Alpha() {}\n")
	write(t, root, "primitives/a/primitive.yml", "primitive: a\nsummary: A.\ncode: [pkg/a/]\n")
	initSymCacheGitRepo(t, root)

	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	baseFS := c.fsys
	cachePath := filepath.Join(root, filepath.FromSlash(symIndexCacheFile))

	failedOnce := false
	c.fsys = hookOpenFS{FS: baseFS, onOpen: func(name string) error {
		if name == "pkg/a/a.go" && !failedOnce {
			failedOnce = true
			return fs.ErrPermission
		}
		return nil
	}}
	if idx := c.LoadOrBuildSymbolIndex(); slices.Contains(idx.Symbols["Alpha"], "pkg/a/a.go") {
		t.Fatalf("expected injected read failure to omit Alpha")
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("incomplete build should not publish cache file: err=%v", err)
	}
	if idx := c.LoadOrBuildSymbolIndex(); !slices.Contains(idx.Symbols["Alpha"], "pkg/a/a.go") {
		t.Fatalf("recovered build should find Alpha: %+v", idx.Symbols)
	}

	_ = os.Remove(cachePath)
	mutatedOnce := false
	c.fsys = hookOpenFS{FS: baseFS, onOpen: func(name string) error {
		if name == "pkg/a/a.go" && !mutatedOnce {
			mutatedOnce = true
			write(t, root, "pkg/a/b.go", "package a\nfunc MidBuild() {}\n")
		}
		return nil
	}}
	_ = c.LoadOrBuildSymbolIndex()
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("mid-build workspace mutation should not publish stale cache file: err=%v", err)
	}
	if idx := c.LoadOrBuildSymbolIndex(); !slices.Contains(idx.Symbols["MidBuild"], "pkg/a/b.go") {
		t.Fatalf("subsequent build should index MidBuild: %+v", idx.Symbols)
	}
	assertSymCacheSkipsNestedGitSubmodule(t, root, cachePath, c)
}

func assertSymCacheSkipsNestedGitSubmodule(t *testing.T, root, cachePath string, c *Registry) {
	t.Helper()
	// A nested .git file (submodule) disables disk caching so edits to files
	// ignored inside the submodule never serve stale symbols.
	_ = os.Remove(cachePath)
	write(t, root, "pkg/dep/.git", "gitdir: ../../.git/modules/dep\n")
	write(t, root, "pkg/dep/gen/sub.go", "package gen\nfunc SubAlpha() {}\n")
	if idx := c.LoadOrBuildSymbolIndex(); !slices.Contains(idx.Symbols["SubAlpha"], "pkg/dep/gen/sub.go") {
		t.Fatalf("expected submodule symbol SubAlpha: %+v", idx.Symbols)
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("nested .git submodule should disable disk cache: err=%v", err)
	}
	write(t, root, "pkg/dep/gen/sub.go", "package gen\nfunc SubBeta() {}\n")
	if idx := c.LoadOrBuildSymbolIndex(); !slices.Contains(idx.Symbols["SubBeta"], "pkg/dep/gen/sub.go") {
		t.Fatalf("expected updated submodule symbol SubBeta without cache staleness: %+v", idx.Symbols)
	}
}

func TestPlanWorkTransitiveDocRunGenObligations(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", "module example.test/docoblig\n\ngo 1.24\n")
	write(t, root, "pkg/ui/ui.go", "package ui\nfunc Render() {}\n")
	write(t, root, "docs/guide.md", "# Guide\n")
	write(t, root, "docs/archive_test.go", "package docs\nimport \"testing\"\nfunc TestArchiveMatches(t *testing.T) {}\n")
	write(t, root, "primitives/ui/primitive.yml", `primitive: ui
summary: UI package.
code: [pkg/ui/]
docs: [docs/guide.md]
`)
	write(t, root, "primitives/docs/primitive.yml", `primitive: docs
summary: Embedded docs.
code: [docs/]
obligations:
  - kind: run_gen
    command: go generate ./docs
    verified_by: docs.TestArchiveMatches
    why: Keep embedded docs archive in sync.
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	plan := c.PlanWork("Update Render in pkg/ui/ui.go", nil)
	if !slices.Contains(plan.Docs, "docs/guide.md") {
		t.Fatalf("expected docs/guide.md in plan.Docs, got %v", plan.Docs)
	}
	if !slices.Contains(plan.ExtraTests, "docs") {
		t.Fatalf("expected transitive docs package in plan.ExtraTests, got %v", plan.ExtraTests)
	}
	if !slices.ContainsFunc(plan.OnChange, func(s string) bool {
		return strings.Contains(s, "go generate ./docs") && strings.Contains(s, "docs.TestArchiveMatches")
	}) {
		t.Fatalf("expected transitive run_gen command in plan.OnChange, got %v", plan.OnChange)
	}
}
