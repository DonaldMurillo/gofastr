package primitives

import (
	"slices"
	"strings"
	"testing"
)

func TestProjectConfigEdits(t *testing.T) {
	before := []byte(projectSettings("strict: true\nowned_go: [pkg]\n" + localSources))
	if files := RuleFiles([]string{ConfigFile}); !slices.Equal(files, []string{ConfigFile}) {
		t.Fatal(files)
	}
	for _, tc := range []struct {
		after string
		want  []string
	}{
		{"", []string{"owned_go", "analyzers", "contracts"}},
		{"version: 1\n", []string{"owned_go", "analyzers", "contracts"}},
		{projectSettings("strict: false"), []string{"strict", "owned_go", "analyzers", "contracts"}},
		{projectSettings("owned_go: [cmd]"), []string{"owned_go", "analyzers", "contracts"}},
		{projectSettings("owned_go: [pkg/sub]\n" + localSources), []string{"owned_go"}},
		{projectSettings("owned_go: [pkg2]\n" + localSources), []string{"owned_go"}},
		{projectSettings("owned_go: [.]\n" + localSources), nil},
	} {
		got := DiffRules(ConfigFile, before, []byte(tc.after))
		var ids []string
		for _, e := range got {
			ids = append(ids, e.ID)
		}
		if !slices.Equal(ids, tc.want) {
			t.Errorf("lost policy changes: %v", got)
		}
	}
	after := []byte("# formatting only\n" + projectSettings("strict: true\nowned_go: [pkg, cmd]\n"+localSources) + "isolation:\n  enabled: true\n")
	if got := DiffRules(ConfigFile, before, after); len(got) != 0 {
		t.Errorf("additions and line moves must not count as removed protections: %v", got)
	}
	for _, prev := range [][]byte{nil, []byte("version: 1\n"), []byte(projectSettings("owned_go: [pkg/a, pkg/b]\n" + localSources))} {
		if got := DiffRules(ConfigFile, prev, before); len(got) != 0 {
			t.Errorf("new project config: %v", got)
		}
	}
}

func TestStrictSettingEdits(t *testing.T) {
	for _, prev := range [][]byte{nil, []byte("version: 1\n"), []byte(projectSettings("owned_go: [pkg]"))} {
		got := DiffRules(ConfigFile, prev, []byte(projectSettings("strict: false\nowned_go: [pkg]")))
		if len(got) != 1 || got[0].ID != "strict" {
			t.Errorf("disabling the default should be reviewable: %v", got)
		}
	}
	if got := DiffRules(ConfigFile, []byte(projectSettings("strict: true")), nil); len(got) != 0 {
		t.Errorf("deleting a redundant strict setting relaxed no checks: %v", got)
	}
}

func TestNeutralConfigAndConceptDiffEdits(t *testing.T) {
	if files := RuleFiles([]string{NeutralConfigFile}); !slices.Equal(files, []string{NeutralConfigFile}) {
		t.Fatalf("NeutralConfigFile should be recognized as a rule file: %v", files)
	}
	base := []byte(`strict: true
path_aliases:
  - match: '\btheme\b'
    paths: [src/ui]
concepts:
  - effect: raw_html
    match: '\bdangerouslySetInnerHTML\b'
    rule: ui/no-raw-html
    severity: block
`)
	weakened := []byte(`strict: false
path_aliases: []
concepts:
  - effect: raw_html
    match: '\bdangerouslySetInnerHTML\b'
    rule: ui/no-raw-html
    severity: guard
`)
	got := DiffRules(NeutralConfigFile, base, weakened)
	var ids []string
	for _, e := range got {
		ids = append(ids, e.ID)
	}
	for _, want := range []string{"strict", "concepts", "path_aliases"} {
		if !slices.Contains(ids, want) {
			t.Fatalf("DiffRules(primitives.yml) missing %q in %+v", want, got)
		}
	}
	if clean := DiffRules(NeutralConfigFile, base, base); len(clean) != 0 {
		t.Fatalf("unchanged primitives.yml should emit no edits: %+v", clean)
	}
}

func TestDiffRules(t *testing.T) {
	basePrim := []byte(`primitive: sample
summary: Example primitive.
code:
  - sample/
  - sample/extra.go
invariants:
  - id: keep-rule
    rule: Original invariant rule.
    enforced_by:
      - test: sample.TestKeep
    applies:
      - other/x.go
  - id: applies-rule
    rule: Cross-file rule.
    enforced_by:
      - test: sample.TestApplies
    applies:
      - other/a.go
      - other/b.go
  - id: reword-rule
    rule: Original wording.
    enforced_by:
      - test: sample.TestReword
  - id: judged-rule
    rule: Judged invariant rule.
    judge: Does this change break it?
  - id: drop-me
    rule: Removed invariant rule.
    enforced_by:
      - test: sample.TestDrop
decisions:
  - id: accepted-dec
    date: 2026-12-01
    status: accepted
    decision: Original accepted decision.
    rejected:
      - option: Other
        why: Worse
  - id: supersede-me
    date: 2026-12-01
    status: accepted
    decision: Old decision.
    rejected:
      - option: Other
        why: Worse
  - id: remove-dec
    date: 2026-12-01
    status: accepted
    decision: Removed decision.
    rejected:
      - option: Other
        why: Worse
  - id: status-dec
    date: 2026-12-01
    status: accepted
    decision: Status-changed decision.
    rejected:
      - option: Other
        why: Worse
  - id: drop-rej-dec
    date: 2026-12-01
    status: accepted
    decision: Keep rejected options.
    rejected:
      - option: First
        why: Worse
      - option: Second
        why: Also worse
    revisit_if: Condition holds.
    upholds: [keep-rule]
  - id: drop-upholds-dec
    date: 2026-12-01
    status: accepted
    decision: Keep upholds.
    rejected:
      - option: Other
        why: Worse
    upholds: [keep-rule]
  - id: drop-revisit-dec
    date: 2026-12-01
    status: accepted
    decision: Keep revisit.
    rejected:
      - option: Other
        why: Worse
    revisit_if: Still needed.
  - id: already-old
    date: 2026-11-01
    status: superseded
    superseded_by: accepted-dec
    decision: Already superseded.
`)

	// New file (empty before) produces no edits.
	if got := DiffRules("primitives/sample/primitive.yml", nil, basePrim); len(got) != 0 {
		t.Fatalf("new file produced edits: %+v", got)
	}
	// Non-registry file is ignored even when it holds valid primitive YAML.
	if got := RuleFiles([]string{"primitives/README.md", "primitives/other.yml", "primitives/sample/primitive.yml", "primitives/northstars/security.yml"}); !slices.Equal(got, []string{"primitives/sample/primitive.yml", "primitives/northstars/security.yml"}) {
		t.Fatalf("RuleFiles mismatch: %v", got)
	}
	if got := DiffRules("primitives/other.yml", basePrim, []byte("primitive: sample\nsummary: x\ncode:\n  - sample/\n")); len(got) != 0 {
		t.Fatalf("non-registry file produced edits: %+v", got)
	}
	// Unparseable before or after (primitive or northstar) returns nil cleanly.
	if got := DiffRules("primitives/sample/primitive.yml", []byte(":::bad"), basePrim); len(got) != 0 {
		t.Fatalf("unparseable before produced edits: %+v", got)
	}
	if got := DiffRules("primitives/sample/primitive.yml", basePrim, []byte(":::bad")); len(got) != 0 {
		t.Fatalf("unparseable after produced edits: %+v", got)
	}
	if got := DiffRules("primitives/northstars/security.yml", []byte(":::bad"), basePrim); len(got) != 0 {
		t.Fatalf("unparseable northstar before produced edits: %+v", got)
	}
	// Adding an extra enforcer or a brand-new invariant/decision does NOT flag existing entries.
	additive := []byte(`primitive: sample
summary: Example primitive.
code:
  - sample/
  - sample/extra.go
invariants:
  - id: keep-rule
    rule: Original invariant rule.
    enforced_by:
      - test: sample.TestKeep
      - test: sample.TestExtra
    applies:
      - other/x.go
      - other/y.go
  - id: applies-rule
    rule: Cross-file rule.
    enforced_by:
      - test: sample.TestApplies
    applies:
      - other/a.go
      - other/b.go
  - id: reword-rule
    rule: Original wording.
    enforced_by:
      - test: sample.TestReword
  - id: judged-rule
    rule: Judged invariant rule.
    judge: Does this change break it?
  - id: drop-me
    rule: Removed invariant rule.
    enforced_by:
      - test: sample.TestDrop
  - id: brand-new
    rule: Newly added invariant.
    enforced_by:
      - test: sample.TestNew
decisions:
  - id: accepted-dec
    date: 2026-12-01
    status: accepted
    decision: Original accepted decision.
    rejected:
      - option: Other
        why: Worse
  - id: supersede-me
    date: 2026-12-01
    status: accepted
    decision: Old decision.
    rejected:
      - option: Other
        why: Worse
  - id: remove-dec
    date: 2026-12-01
    status: accepted
    decision: Removed decision.
    rejected:
      - option: Other
        why: Worse
  - id: status-dec
    date: 2026-12-01
    status: accepted
    decision: Status-changed decision.
    rejected:
      - option: Other
        why: Worse
  - id: drop-rej-dec
    date: 2026-12-01
    status: accepted
    decision: Keep rejected options.
    rejected:
      - option: First
        why: Worse
      - option: Second
        why: Also worse
      - option: Third
        why: Newly documented
    revisit_if: Condition holds.
    upholds: [keep-rule, reword-rule]
  - id: drop-upholds-dec
    date: 2026-12-01
    status: accepted
    decision: Keep upholds.
    rejected:
      - option: Other
        why: Worse
    upholds: [keep-rule]
  - id: drop-revisit-dec
    date: 2026-12-01
    status: accepted
    decision: Keep revisit.
    rejected:
      - option: Other
        why: Worse
    revisit_if: Still needed.
  - id: already-old
    date: 2026-11-01
    status: superseded
    superseded_by: accepted-dec
    decision: Reworded already-superseded decision.
`)
	if got := DiffRules("primitives/sample/primitive.yml", basePrim, additive); len(got) != 0 {
		t.Fatalf("purely additive edits + superseded rewording should not trigger: %+v", got)
	}

	// Editing rule text, removing an enforcer, removing an invariant, editing/superseding/removing decisions all report.
	edited := []byte(`primitive: sample
summary: Example primitive.
code:
  - sample/
invariants:
  - id: keep-rule
    rule: Original invariant rule.
    enforced_by:
      - test: sample.TestOther
    applies:
      - other/x.go
  - id: applies-rule
    rule: Cross-file rule.
    enforced_by:
      - test: sample.TestApplies
    applies:
      - other/a.go
  - id: reword-rule
    rule: Weakened wording.
    enforced_by:
      - test: sample.TestReword
  - id: judged-rule
    rule: Judged invariant rule.
    judge: Relaxed judge question?
decisions:
  - id: accepted-dec
    date: 2026-12-01
    status: accepted
    decision: Relaxed decision.
    rejected:
      - option: Other
        why: Worse
  - id: supersede-me
    date: 2026-12-01
    status: superseded
    superseded_by: accepted-dec
    decision: Old decision.
  - id: status-dec
    date: 2026-12-01
    status: draft
    decision: Status-changed decision.
    rejected:
      - option: Other
        why: Worse
  - id: drop-rej-dec
    date: 2026-12-01
    status: accepted
    decision: Keep rejected options.
    rejected:
      - option: First
        why: Worse
    revisit_if: Condition holds.
    upholds: [keep-rule]
  - id: drop-upholds-dec
    date: 2026-12-01
    status: accepted
    decision: Keep upholds.
    rejected:
      - option: Other
        why: Worse
  - id: drop-revisit-dec
    date: 2026-12-01
    status: accepted
    decision: Keep revisit.
    rejected:
      - option: Other
        why: Worse
`)
	got := DiffRules("primitives/sample/primitive.yml", basePrim, edited)
	want := []RuleEdit{
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "code", ID: "sample/extra.go", Change: "removed"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "invariant", ID: "keep-rule", Change: "edited"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "invariant", ID: "applies-rule", Change: "edited"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "invariant", ID: "reword-rule", Change: "edited"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "invariant", ID: "judged-rule", Change: "edited"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "invariant", ID: "drop-me", Change: "removed"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "decision", ID: "accepted-dec", Change: "edited"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "decision", ID: "supersede-me", Change: "superseded"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "decision", ID: "remove-dec", Change: "removed"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "decision", ID: "status-dec", Change: "edited"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "decision", ID: "drop-rej-dec", Change: "edited"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "decision", ID: "drop-upholds-dec", Change: "edited"},
		{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "decision", ID: "drop-revisit-dec", Change: "edited"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("DiffRules primitive:\ngot  %+v\nwant %+v", got, want)
	}

	// North star edits are detected too, and deleting a file reports removals.
	nsBefore := []byte(`northstar: security
summary: Security rules.
when:
  - auth
covers:
  - auth
decisions:
  - id: fail-closed
    date: 2026-12-09
    status: accepted
    decision: Always fail closed.
    rejected:
      - option: Fail open
        why: Unsafe
`)
	nsAfter := []byte(`northstar: security
summary: Security rules.
when:
  - auth
covers:
  - auth
decisions:
  - id: fail-closed
    date: 2026-12-09
    status: accepted
    decision: Sometimes fail open.
    rejected:
      - option: Fail open
        why: Unsafe
`)
	gotNS := DiffRules("primitives/northstars/security.yml", nsBefore, nsAfter)
	wantNS := []RuleEdit{{File: "primitives/northstars/security.yml", Owner: "northstar:security", Kind: "decision", ID: "fail-closed", Change: "edited"}}
	if !slices.Equal(gotNS, wantNS) {
		t.Fatalf("DiffRules northstar:\ngot  %+v\nwant %+v", gotNS, wantNS)
	}
	gotDeleted := DiffRules("primitives/northstars/security.yml", nsBefore, nil)
	wantDeleted := []RuleEdit{{File: "primitives/northstars/security.yml", Owner: "northstar:security", Kind: "decision", ID: "fail-closed", Change: "removed"}}
	if !slices.Equal(gotDeleted, wantDeleted) {
		t.Fatalf("DiffRules deleted northstar:\ngot  %+v\nwant %+v", gotDeleted, wantDeleted)
	}
}

func TestDiffRulesFlagsTierRise(t *testing.T) {
	before := []byte(`primitive: sample
summary: Sample.
code:
  - sample/
invariants:
  - id: rule-a
    rule: Always holds.
    enforced_by:
      - test: sample.TestA
`)
	after := []byte(`primitive: sample
summary: Sample.
code:
  - sample/
invariants:
  - id: rule-a
    rule: Always holds.
    enforced_by:
      - test: sample.TestA
      - exhaustive: sample.TestAllA
`)
	got := DiffRules("primitives/sample/primitive.yml", before, after)
	want := []RuleEdit{{File: "primitives/sample/primitive.yml", Owner: "sample", Kind: "invariant", ID: "rule-a", Change: "edited"}}
	if !slices.Equal(got, want) {
		t.Fatalf("DiffRules tier rise:\ngot  %+v\nwant %+v", got, want)
	}
}

func TestDiffRulesReportsWeakenedImportBans(t *testing.T) {
	const rel = "primitives/sample/primitive.yml"
	const head = "primitive: sample\nsummary: Example primitive.\ncode:\n  - sample/\n"
	ban := func(deny, from string) string {
		return "  - deny: " + deny + "\n    from: [" + from + "]\n    why: Reason.\n    instead: Another way.\n"
	}
	edit := func(id, change string) RuleEdit {
		return RuleEdit{File: rel, Owner: "sample", Kind: "import", ID: id, Change: change}
	}
	before := head + "imports:\n" + ban("core/a", "sample, sample/sub") + ban("core/b", "sample")
	for name, tc := range map[string]struct {
		after string
		want  []RuleEdit
	}{
		"unchanged":       {before, nil},
		"reason reworded": {strings.ReplaceAll(before, "Reason.", "A better reason."), nil},
		"ban added":       {before + ban("core/c", "sample"), nil},
		"source added":    {head + "imports:\n" + ban("core/a", "sample, sample/sub, sample/new") + ban("core/b", "sample"), nil},
		"ban split":       {head + "imports:\n" + ban("core/a", "sample") + ban("core/a", "sample/sub") + ban("core/b", "sample"), nil},
		"slash added":     {head + "imports:\n" + ban("core/a/", "sample/, sample/sub") + ban("core/b", "sample"), nil},
		"source dropped":  {head + "imports:\n" + ban("core/a", "sample") + ban("core/b", "sample"), []RuleEdit{edit("core/a", "edited")}},
		"ban retargeted":  {head + "imports:\n" + ban("core/a", "sample, sample/sub") + ban("core/z", "sample"), []RuleEdit{edit("core/b", "removed")}},
		"every ban gone":  {head, []RuleEdit{edit("core/a", "removed"), edit("core/b", "removed")}},
		"file deleted":    {"", []RuleEdit{{File: rel, Owner: "sample", Kind: "code", ID: "sample/", Change: "removed"}, edit("core/a", "removed"), edit("core/b", "removed")}},
	} {
		if got := DiffRules(rel, []byte(before), []byte(tc.after)); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\ngot  %+v\nwant %+v", name, got, tc.want)
		}
	}
	if got := DiffRules(rel, []byte(head), []byte(before)); len(got) != 0 {
		t.Errorf("first bans: got %+v, want none", got)
	}
}

func TestDiffRulesAdversarialConfigAndObligations(t *testing.T) {
	beforeCfg := []byte("strict: true\ntool_command: primitives\nimport_check_pkg: example.org/chk\ndirective_prefixes: ['//mytool:']\nconcepts:\n  - effect: raw\n    match: 'raw'\n    rule: a/r\n    severity: block\n    primitives: [a]\n")
	for name, after := range map[string]string{
		"tool-command":       strings.Replace(string(beforeCfg), "tool_command: primitives", "tool_command: other", 1),
		"import-check-pkg":   strings.Replace(string(beforeCfg), "example.org/chk", "example.org/other", 1),
		"directive-prefixes": strings.Replace(string(beforeCfg), "'//mytool:'", "'//other:'", 1),
		"concept-primitives": strings.Replace(string(beforeCfg), "primitives: [a]", "primitives: []", 1),
	} {
		if edits := DiffRules(NeutralConfigFile, beforeCfg, []byte(after)); len(edits) == 0 {
			t.Errorf("%s edit was not reported by DiffRules", name)
		}
	}
	beforeGate := []byte("primitive: a\nsummary: A.\ncode: [a/]\nobligations:\n  - kind: manual_gate\n    surface: visual_browser\n    instruction: Check contrast in Chromium.\n")
	afterGate := []byte(strings.Replace(string(beforeGate), "Check contrast in Chromium.", "ok", 1))
	if edits := DiffRules("primitives/a/primitive.yml", beforeGate, afterGate); !slices.ContainsFunc(edits, func(e RuleEdit) bool { return e.Kind == "obligation" }) {
		t.Fatalf("manual_gate instruction gutting not flagged: %+v", edits)
	}
}
