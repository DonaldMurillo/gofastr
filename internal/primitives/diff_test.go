//gofastr:test-reads **
//gofastr:test-reads /AGENTS.md
//gofastr:test-reads /CLAUDE.md
//gofastr:test-reads primitives/ *.go
//gofastr:test-reads primitives/
//gofastr:test-reads *.go
//gofastr:test-reads *.md

package primitives

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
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
		{projectSettings("owned_source: [pkg]\n" + localSources), []string{"owned_go"}},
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

func TestSourceOwnershipEdits(t *testing.T) {
	before := []byte(projectSettings("owned_source: [web, pkg]"))
	for after, want := range map[string]int{
		"owned_source: [web]":           1,
		"owned_source: [web/app, pkg]":  1,
		"owned_go: [web, pkg]":          1,
		"owned_source: [.]":             0,
		"owned_source: [pkg, web, cmd]": 0,
	} {
		got := DiffRules(ConfigFile, before, []byte(projectSettings(after)))
		if len(got) != want || (want == 1 && got[0].ID != "owned_source") {
			t.Errorf("%s: %v", after, got)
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

func TestHostEnvironmentDuringCrossCompilation(t *testing.T) {
	t.Setenv("GOOS", runtime.GOOS)
	t.Setenv("GOARCH", runtime.GOARCH)
	t.Setenv("CC", "custom-cc")
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("GOAMD64", "v4")
	env := HostEnv(exec.Command("go"))
	if !slices.Contains(env, "CC=custom-cc") || !slices.Contains(env, "GOAMD64=v4") {
		t.Error("native settings must be kept")
	}
	t.Setenv("GOOS", "js")
	t.Setenv("GOARCH", "wasm")
	for _, env := range [][]string{HostEnv(exec.Command("go")), ToolEnv(exec.Command("go"))} {
		for _, target := range []string{"CC=custom-cc", "CGO_ENABLED=1", "GOAMD64=v4"} {
			if slices.Contains(env, target) {
				t.Errorf("cross-build setting %q reached a host command", target)
			}
		}
	}
}

func TestWorkspaceLookupSkipsDirectories(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "app")
	if err := os.MkdirAll(filepath.Join(dir, "go.work"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "auto")
	write(t, parent, "go.work", "go 1.27\nuse ./app\n")
	if got := workspaceFile(dir); got != filepath.Join(parent, "go.work") {
		t.Errorf("found %q instead of the parent workspace", got)
	}
}

func lastWorkspaceSetting(env []string) string {
	for _, entry := range slices.Backward(env) {
		if work, ok := strings.CutPrefix(entry, "GOWORK="); ok {
			return work
		}
	}
	return "unset"
}

func TestProjectEnvPicksTheWorkspace(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(parent, "app")
	write(t, parent, "app/go.mod", "module example.test/app\n")
	write(t, parent, "go.work", "go 1.27\nuse ./app\n")
	write(t, parent, "abs.work", "go 1.27\nuse "+filepath.ToSlash(app)+"\n")
	write(t, parent, "other.work", "go 1.27\nuse ./elsewhere\n")
	write(t, parent, "broken.work", "use (\n")
	for _, tc := range []struct{ gowork, want string }{
		{"off", "off"},
		{"auto", filepath.Join(parent, "go.work")},
		{filepath.Join(parent, "abs.work"), filepath.Join(parent, "abs.work")},
		{filepath.Join(parent, "other.work"), "off"},
		{filepath.Join(parent, "broken.work"), filepath.Join(parent, "broken.work")},
		{filepath.Join(parent, "missing.work"), filepath.Join(parent, "missing.work")},
		{"relative.work", "relative.work"},
	} {
		t.Setenv("GOWORK", tc.gowork)
		cmd := exec.Command("go")
		cmd.Dir = app
		if got := lastWorkspaceSetting(ProjectEnv(cmd)); got != tc.want {
			t.Errorf("GOWORK=%s gave the project GOWORK=%s, want %s", tc.gowork, got, tc.want)
		}
	}
}

func TestMatchingAncestorKeepsTheCallersSpelling(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	physical, link := filepath.Join(base, "real"), filepath.Join(base, "link")
	write(t, physical, "app/go.mod", "module example.test/app\n")
	if err := os.Symlink(physical, link); err != nil {
		t.Skip(err)
	}
	for _, tc := range []struct{ start, target, want string }{
		{filepath.Join(physical, "app"), physical, physical},
		{filepath.Join(link, "app"), physical, link},
		{filepath.Join(link, "app"), filepath.Join(base, "missing"), filepath.Join(base, "missing")},
		{base, physical, physical},
	} {
		if got := matchingAncestor(tc.start, tc.target); got != tc.want {
			t.Errorf("matchingAncestor(%s, %s) = %s, want %s", tc.start, tc.target, got, tc.want)
		}
	}
	t.Setenv("GOWORK", filepath.Join(physical, "go.work"))
	if got := workspaceFile(filepath.Join(link, "app")); got != filepath.Join(link, "go.work") {
		t.Errorf("workspace for a linked checkout = %s", got)
	}
}

const validNorthStar = `northstar: security
summary: Trust boundaries and fail-closed defaults.
when:
  - adding auth or session checks
  - reading forwarding headers
covers:
  - store
invariants:
  - id: fail-closed
    rule: Unknown inputs fail closed.
    enforced_by:
      - test: pkg/store.TestOrder
    applies:
      - pkg/heavy/
decisions:
  - id: old-trust
    status: superseded
    superseded_by: fail-closed-default
    decision: Allow empty callers.
  - id: fail-closed-default
    date: 2026-12-09
    status: accepted
    decision: Reject unknown callers by default.
    rejected:
      - option: Fall back to anonymous access.
        why: Silent fallbacks hide misconfiguration.
    revisit_if: A public endpoint opts in explicitly.
    upholds: [fail-closed, store/rows-keep-order]
`

func TestValidNorthStarIsClean(t *testing.T) {
	root := coveredStore(t)
	if got := lint(t, root); len(got) != 0 {
		t.Fatalf("valid north star has findings:\n%s", strings.Join(got, "\n"))
	}
}

func TestNorthStarLintRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, file, old, new, want string
	}{
		{"wrong-declared-id", "primitives/northstars/security.yml", "northstar: security", "northstar: other", `northstar is "other" but the file name makes it "security"`},
		{"bad-file-stem", "primitives/northstars/BadName.yml", "northstar: security", "northstar: BadName", "must be kebab-case"},
		{"collides-with-primitive", "primitives/northstars/store.yml", "northstar: security", "northstar: store", `collides with primitive "store"`},
		{"missing-when", "primitives/northstars/security.yml", "when:\n  - adding auth or session checks\n  - reading forwarding headers\n", "", "missing when"},
		{"missing-covers", "primitives/northstars/security.yml", "covers:\n  - store\n", "", "missing covers"},
		{"unknown-cover", "primitives/northstars/security.yml", "  - store", "  - missing-prim", `covers "missing-prim" names no primitive`},
		{"duplicate-cover", "primitives/northstars/security.yml", "  - store", "  - store\n  - store", `covers "store" is listed twice`},
		{"accepted-missing-date", "primitives/northstars/security.yml", "    date: 2026-12-09\n", "", "is missing date"},
		{"accepted-missing-rejected", "primitives/northstars/security.yml", "    rejected:\n      - option: Fall back to anonymous access.\n        why: Silent fallbacks hide misconfiguration.\n", "", "has no rejected alternative"},
		{"missing-decisions", "primitives/northstars/security.yml", "decisions:\n  - id: old-trust\n    status: superseded\n    superseded_by: fail-closed-default\n    decision: Allow empty callers.\n  - id: fail-closed-default\n    date: 2026-12-09\n    status: accepted\n    decision: Reject unknown callers by default.\n    rejected:\n      - option: Fall back to anonymous access.\n        why: Silent fallbacks hide misconfiguration.\n    revisit_if: A public endpoint opts in explicitly.\n    upholds: [fail-closed, store/rows-keep-order]\n", "", "missing decisions"},
		{"duplicate-decision-id", "primitives/northstars/security.yml", "  - id: old-trust", "  - id: fail-closed-default", `decision "fail-closed-default" is declared twice`},
		{"invalid-date", "primitives/northstars/security.yml", "date: 2026-12-09", "date: not-a-date", `date "not-a-date" for "fail-closed-default" must be YYYY-MM-DD`},
		{"invalid-status", "primitives/northstars/security.yml", "status: accepted", "status: draft", `status "draft" for "fail-closed-default" must be accepted or superseded`},
		{"accepted-with-superseded-by", "primitives/northstars/security.yml", "    status: accepted", "    status: accepted\n    superseded_by: old-trust", `decision "fail-closed-default" is accepted but names superseded_by`},
		{"superseded-missing-successor", "primitives/northstars/security.yml", "superseded_by: fail-closed-default", "superseded_by: missing-id", `superseded_by must name another decision of this north star`},
		{"superseded-self-successor", "primitives/northstars/security.yml", "superseded_by: fail-closed-default", "superseded_by: old-trust", `superseded_by must name another decision of this north star`},
		{"superseded-with-upholds", "primitives/northstars/security.yml", "    decision: Allow empty callers.", "    decision: Allow empty callers.\n    upholds: [fail-closed]", "must not uphold live invariants"},
		{"superseded-with-revisit", "primitives/northstars/security.yml", "    decision: Allow empty callers.", "    decision: Allow empty callers.\n    revisit_if: Later.", "must not carry revisit_if"},
		{"unknown-upholds", "primitives/northstars/security.yml", "upholds: [fail-closed, store/rows-keep-order]", "upholds: [nope]", `upholds "nope" names no invariant`},
		{"check-without-paths", "primitives/northstars/security.yml", "      - test: pkg/store.TestOrder\n    applies:\n      - pkg/heavy/\n", "      - check: \"forbid_call(os.Exit)\"\n", "check forbid_call has no target paths"},
		{"unknown-applies", "primitives/northstars/security.yml", "      - pkg/heavy/", "      - pkg/none/", `applies "pkg/none/" matches no file`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, validPrimitive)
			body := strings.Replace(validNorthStar, tc.old, tc.new, 1)
			write(t, root, tc.file, body)
			got := lint(t, root)
			if !strings.Contains(strings.Join(got, "\n"), tc.want) {
				t.Errorf("want finding containing %q, got:\n%s", tc.want, strings.Join(got, "\n"))
			}
		})
	}
}

func TestNorthStarOwnershipAndAbout(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "primitives/northstars/security.yml", validNorthStar)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatal(err, findings)
	}
	defer c.Close()

	if stars := c.NorthStarsForFile("pkg/store/store.go"); len(stars) != 1 || stars[0].ID != "security" {
		t.Fatalf("NorthStarsForFile(store.go) = %+v, want [security]", stars)
	}
	if applied := c.AppliedTo("pkg/heavy/heavy.go"); len(applied) != 2 || applied[0].OwnerID() != "security" {
		t.Fatalf("AppliedTo(heavy.go) = %+v, want security first then store", applied)
	}
	res := c.About("adding auth session checks")
	if len(res.NorthStars) != 1 || res.NorthStars[0].NorthStar.ID != "security" {
		t.Fatalf("About north stars = %+v, want [security]", res.NorthStars)
	}
	if len(res.Primitives) != 1 || res.Primitives[0].Primitive.ID != "store" {
		t.Fatalf("About primitives = %+v, want [store] via north-star fallback", res.Primitives)
	}
}

func aboutScores(res AboutResult) string {
	var out []string
	for _, m := range res.NorthStars {
		out = append(out, fmt.Sprintf("star:%s=%d", m.NorthStar.ID, m.Score))
	}
	for _, m := range res.Primitives {
		out = append(out, fmt.Sprintf("prim:%s=%d", m.Primitive.ID, m.Score))
	}
	for _, m := range res.Decisions {
		out = append(out, fmt.Sprintf("dec:%s/%s=%d", m.Primitive.ID, m.Decision.ID, m.Score))
	}
	return strings.Join(out, " ")
}

func TestAboutRanksAndTrims(t *testing.T) {
	accepted := func(id, text string) Decision { return Decision{ID: id, Status: StatusAccepted, Decision: text} }
	c := &Registry{NorthStars: []*NorthStar{
		{ID: "zeta", Summary: "Token."},
		{ID: "lexer", Summary: "Tokenizer internals."},
		{ID: "crypto", Summary: "Token signing.", Covers: []Ref{{Value: "signer"}}},
		{ID: "audit", Summary: "Token trails.", Decisions: []Decision{{ID: "old", Status: StatusSuperseded, Decision: "Log every token."}}},
		{ID: "expiry", Summary: "Token expiry.", Covers: []Ref{{Value: "vault"}}, Decisions: []Decision{accepted("rotate", "Rotate each token.")}},
		{ID: "empty", Summary: "Orphan rules."},
	}, Primitives: []*Primitive{
		{ID: "vault", Summary: "Holds secrets.", Decisions: []Decision{accepted("v1", "One token store.")}},
		{ID: "signer", Summary: "Signs a token.", Decisions: []Decision{{ID: "s0", Status: StatusSuperseded, Decision: "Any token."}, accepted("s1", "Tokenizer stays.")}},
		{ID: "signer.keys", Summary: "Token keys."},
		{ID: "misc", Summary: "Parses a token."},
	}}
	for i := range 12 {
		c.Primitives = append(c.Primitives, &Primitive{ID: fmt.Sprintf("p%02d", i), Summary: "Token."})
	}
	for i := range 7 {
		c.Primitives[3].Decisions = append(c.Primitives[3].Decisions, accepted(fmt.Sprintf("d%d", i), "Keep the token."))
	}
	for _, tc := range []struct{ query, want string }{
		{"the a of", ""},
		{"orphan", "star:empty=14"},
		{"expiry token", "star:expiry=134 prim:misc=46 prim:vault=38 prim:signer=28 prim:p00=26"},
		{"token", "star:expiry=20 star:audit=14 star:crypto=14 prim:misc=46 prim:vault=38 prim:signer=36 prim:p00=26 prim:p01=26"},
	} {
		got := aboutScores(c.About(tc.query))
		if !strings.HasPrefix(got, tc.want) || tc.want == "" && got != "" {
			t.Errorf("About(%q) = %s, want it to start %s", tc.query, got, tc.want)
		}
	}
	got := aboutScores(c.About("token"))
	if strings.Count(got, "prim:") != 12 || strings.Contains(got, "signer.keys") || strings.Contains(got, "p09") {
		t.Errorf("primitives were not cut to the best twelve: %s", got)
	}
	if want := " dec:misc/d0=8 dec:misc/d1=8 dec:misc/d2=8 dec:misc/d3=8 dec:misc/d4=8 dec:misc/d5=8 dec:misc/d6=8 dec:vault/v1=8"; !strings.HasSuffix(got, want) {
		t.Errorf("decisions = %s, want the best eight: %s", got, want)
	}
}

var sentenceBreak = regexp.MustCompile(`[.!?]\s+\S`)

func TestRepoRegistryIsClean(t *testing.T) {
	c, findings, err := Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	findings = append(findings, c.Lint()...)
	for _, f := range findings {
		t.Error(f)
	}
	if len(c.Primitives) == 0 {
		t.Fatal("the repo registry holds no primitive: the check would pass on an empty tree")
	}
	stale, err := c.Stale()
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range slices.Sorted(maps.Keys(stale)) {
		t.Errorf("%s is %s: run `go run ./cmd/primitives gen`", rel, stale[rel])
	}
	for _, p := range c.Primitives {
		if sentenceBreak.MatchString(p.Summary) {
			t.Errorf("%s: summary must be one sentence, got %q", p.File, p.Summary)
		}
	}
	for _, ns := range c.NorthStars {
		if sentenceBreak.MatchString(ns.Summary) {
			t.Errorf("%s: summary must be one sentence, got %q", ns.File, ns.Summary)
		}
	}
}

// agentsMDMaxLines is the guide/stays-short limit.
const agentsMDMaxLines = 60

func TestAgentsMDStaysShort(t *testing.T) {
	guide, err := os.ReadFile(filepath.Join("..", "..", "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	lines := guideLineCount(guide)
	if lines > agentsMDMaxLines {
		t.Errorf("AGENTS.md is %d lines, over the %d-line limit (guide/stays-short): move the new rule into the primitive it governs, or into docs/contributing.md when no primitive can own it", lines, agentsMDMaxLines)
	}
}

func TestClaudeMDOnlyImportsAgentsMD(t *testing.T) {
	got, err := os.ReadFile(filepath.Join("..", "..", "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "@AGENTS.md" {
		t.Errorf("CLAUDE.md holds %q, want only the line @AGENTS.md (guide/claude-md-only-imports): put the text in AGENTS.md, which every agent reads", got)
	}
}

func TestRuleRefsIgnoreTheSeparator(t *testing.T) {
	got := ruleRefs("1. A rule: `a/b-c`.\n2. Another rule \u2014 `ui.x/not-a-rule`.\n3. Survey `framework/ui` first.\n- not numbered `c/d`\n4. Two of them: `e.f/g`, `h/i-j`.\n")
	want := [][2]string{{"a", "b-c"}, {"ui.x", "not-a-rule"}, {"e.f", "g"}, {"h", "i-j"}}
	if !slices.Equal(got, want) {
		t.Errorf("ruleRefs = %v, want %v", got, want)
	}
}

func TestAgentsMDNamesRealRules(t *testing.T) {
	root := filepath.Join("..", "..")
	guide, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	named := 0
	for _, ref := range ruleRefs(string(guide)) {
		named++
		p := c.Primitive(ref[0])
		if p == nil {
			t.Errorf("AGENTS.md names %s/%s, and there is no primitive %s", ref[0], ref[1], ref[0])
			continue
		}
		if c.Invariant(p, ref[1]) == nil {
			t.Errorf("AGENTS.md names %s/%s, which is not an invariant of %s", ref[0], ref[1], ref[0])
		}
	}
	if named == 0 {
		t.Fatal("AGENTS.md names no registry invariant: the hard rules lost their pointers")
	}
}

// sweptTrees are the trees PLAN.md steps 2 and 4 cover (plus kiln): every non-test Go
// file under one has an owner (app/every-file-has-an-owner).
var sweptTrees = []string{"framework", "core", "core-ui", "battery", "cmd", "internal", "kiln"}

func TestCoveredPackagesHaveNoUnownedFile(t *testing.T) {
	c, _, err := Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, tree := range sweptTrees {
		err := walkGoSources(c.fsys, tree, skipSourceDir, func(rel string) {
			if len(c.Chain(rel)) == 0 {
				t.Errorf("%s has no owner: add it to the code list of the primitive whose job it does, or add a primitive", rel)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestEveryPrimitiveHasANorthStar ensures no primitive sits outside the
// top-level north stars under primitives/northstars/.
func TestEveryPrimitiveHasANorthStar(t *testing.T) {
	c, _, err := Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	l := c.newLinter()
	l.requireCoverage()
	for _, finding := range l.out {
		t.Error(finding)
	}
}

// TestNoTwinWaitsToBeMerged holds this repository to one implementation per
// job (tools.primitives.registry/no-twin-waits-to-be-merged). The format
// still reads an entry with no status, because older trees and the replay
// eval's overlays hold such entries.
func TestNoTwinWaitsToBeMerged(t *testing.T) {
	c, _, err := Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	l := c.newLinter()
	l.requireResolvedTwins()
	for _, finding := range l.out {
		t.Error(finding)
	}
}

// TestSupersededDecisionsHoldNoUpholdsOrRevisitIf ensures superseded
// decisions in this repository never claim to uphold live invariants or carry
// stale revisit triggers (tooling/registry-records-enduring-trade-offs-only).
func TestSupersededDecisionsHoldNoUpholdsOrRevisitIf(t *testing.T) {
	c, _, err := Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	check := func(owner string, decisions []Decision) {
		for _, d := range decisions {
			if d.Status != StatusSuperseded {
				continue
			}
			if len(d.Upholds) > 0 {
				t.Errorf("%s/%s: superseded decision still upholds %v: move upholds to its replacement (%s) and remove upholds here", owner, d.ID, d.Upholds, d.SupersededBy)
			}
			if strings.TrimSpace(d.RevisitIf) != "" {
				t.Errorf("%s/%s: superseded decision still carries revisit_if %q: remove revisit_if on superseded entries", owner, d.ID, d.RevisitIf)
			}
		}
	}
	for _, p := range c.Primitives {
		check(p.ID, p.Decisions)
	}
	for _, ns := range c.NorthStars {
		check("northstars/"+ns.ID, ns.Decisions)
	}
}

// TestAcceptedDecisionsHaveDateAndRejected ensures every accepted decision in
// this repository records both when it was made and at least one rejected
// alternative (tooling/registry-records-enduring-trade-offs-only).
func TestAcceptedDecisionsHaveDateAndRejected(t *testing.T) {
	c, _, err := Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	check := func(owner string, decisions []Decision) {
		for _, d := range decisions {
			if d.Status != StatusAccepted {
				continue
			}
			if strings.TrimSpace(d.Date) == "" {
				t.Errorf("%s/%s: accepted decision has no date", owner, d.ID)
			}
			if len(d.Rejected) == 0 {
				t.Errorf("%s/%s: accepted decision has no rejected option (record a decision only where something lost)", owner, d.ID)
			}
		}
	}
	for _, p := range c.Primitives {
		check(p.ID, p.Decisions)
	}
	for _, ns := range c.NorthStars {
		check("northstars/"+ns.ID, ns.Decisions)
	}
}

type commentCeiling struct {
	dir     string
	codeBps int
	testBps int
}

func TestCommentRatioStaysUnderCeiling(t *testing.T) {
	root := filepath.Join("..", "..")
	ceilings := []commentCeiling{
		{dir: ".", codeBps: 469, testBps: 414},
		{dir: "core", codeBps: 607, testBps: 177},
		{dir: "core-ui", codeBps: 533, testBps: 823},
		{dir: "framework", codeBps: 578, testBps: 357},
		{dir: "battery", codeBps: 535, testBps: 229},
		{dir: "cmd", codeBps: 268, testBps: 394},
		{dir: "internal", codeBps: 293, testBps: 533},
		{dir: "kiln", codeBps: 259, testBps: 935},
		{dir: "examples", codeBps: 340, testBps: 309},
	}
	for _, c := range ceilings {
		lines, err := countGoLines(os.DirFS(filepath.Join(root, c.dir)))
		if err != nil {
			t.Fatal(err)
		}
		checkCommentBps(t, c.dir, "code", lines.codeComments, lines.codeLines, c.codeBps)
		checkCommentBps(t, c.dir, "tests", lines.testComments, lines.testLines, c.testBps)
	}
}

func checkCommentBps(t *testing.T, dir, kind string, comments, total, maxBps int) {
	t.Helper()
	if total == 0 {
		t.Fatalf("%s (%s): no Go lines counted", dir, kind)
	}
	gotBps := comments * 10000 / total
	if gotBps > maxBps {
		t.Errorf("%s (%s): comment ratio %.2f%% (%d/%d) exceeds ceiling %.2f%% — move rules into primitives/ instead of adding code comments",
			dir, kind, float64(gotBps)/100, comments, total, float64(maxBps)/100)
	}
}

const repoTestFilesCeiling = 1410

func TestTestToProdRatioStaysUnderCeiling(t *testing.T) {
	root := filepath.Join("..", "..")
	ceilings := []struct {
		dir    string
		maxBps int
	}{
		{".", 12500},
		{"core", 15000},
		{"core-ui", 23000},
		{"framework", 15000},
		{"battery", 13500},
		{"cmd", 13500},
		{"internal", 5500},
		{"kiln", 17500},
		{"examples", 6000},
	}
	for _, c := range ceilings {
		lines, err := countGoLines(os.DirFS(filepath.Join(root, c.dir)))
		if err != nil {
			t.Fatal(err)
		}
		if lines.codeLines == 0 {
			t.Fatalf("%s: no production Go lines counted", c.dir)
		}
		gotBps := lines.testLines * 10000 / lines.codeLines
		if gotBps > c.maxBps {
			t.Errorf("%s: test/prod line ratio %.2f%% (%d/%d) exceeds ceiling %.2f%% — use table-driven tests and shared fixtures instead of copy-pasted boilerplate",
				c.dir, float64(gotBps)/100, lines.testLines, lines.codeLines, float64(c.maxBps)/100)
		}
		if c.dir == "." && lines.testFiles > repoTestFilesCeiling {
			t.Errorf("non-generated *_test.go file count = %d > ceiling %d — extend existing test suites instead of spawning new files",
				lines.testFiles, repoTestFilesCeiling)
		}
	}
}

const (
	nonWebsiteMarkdownCeiling = 71
	docsDirMarkdownCeiling    = 8
)

func TestNonWebsiteDocsStayUnderCeiling(t *testing.T) {
	root := filepath.Join("..", "..")
	total, docsCount := countNonWebsiteMarkdown(t, root)
	if total > nonWebsiteMarkdownCeiling {
		t.Errorf("non-website markdown count = %d > ceiling %d — add user docs to the website (framework/docs/content/) and rules to primitives/", total, nonWebsiteMarkdownCeiling)
	}
	if docsCount > docsDirMarkdownCeiling {
		t.Errorf("docs/ markdown count = %d > ceiling %d — add user docs to the website (framework/docs/content/) and rules to primitives/", docsCount, docsDirMarkdownCeiling)
	}
}

func countNonWebsiteMarkdown(t *testing.T, root string) (total, docsCount int) {
	t.Helper()
	files, err := markdownFiles(os.DirFS(root), "evals", "framework/docs/content", "examples/site", "changelog")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasPrefix(name, "docs/") {
			docsCount++
		}
	}
	return len(files), docsCount
}

func TestFormalAssuranceFloor(t *testing.T) {
	c, findings, err := Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if len(findings) != 0 {
		t.Fatalf("registry parse findings: %v", findings)
	}
	claims := []struct {
		ref     string
		minTier string
	}{
		{"crud.scope/unscoped-entity-requires-session", TierFormal},
		{"crud.scope/blank-write-refused", TierFormal},
		{"crud.scope/gates-ignore-cross-owner-marker", TierFormal},
		{"crud.scope/gate-order", TierFormal},
		{"crud.scope/missing-owner-or-tenant-is-401", TierFormal},
		{"crud.scope/cross-owner-read-is-read-only", TierFormal},
		{"crud.scope/read-scope-renders-safely", TierProperty},
		{"crud.scope/events-read-scope-fails-closed", TierProperty},
		{"stream.hub/broadcast-never-waits-on-a-connection", TierProperty},
		{"stream.hub/watcher-ends-with-registration", TierProperty},
		{"stream.hub/stop-closes-and-refuses", TierProperty},
		{"tools.analyzers.readscopebuilder/readscope-only-through-builder", TierFormal},
	}
	for _, claim := range claims {
		inv := c.Invariant(nil, claim.ref)
		if inv == nil {
			t.Errorf("pinned invariant %q no longer exists", claim.ref)
			continue
		}
		if tierRank(inv.Tier()) < tierRank(claim.minTier) {
			t.Errorf("invariant %q regressed to tier %q, want >= %q", claim.ref, inv.Tier(), claim.minTier)
		}
	}
}

func storeWithParity(t *testing.T) string {
	t.Helper()
	return fixture(t, strings.Replace(validPrimitive, "  - job: Sorting rows\n", "  - job: Sorting rows\n    status: apart\n    parity: [pkg/store.TestOrder]\n", 1))
}

func coveredStore(t *testing.T) string {
	t.Helper()
	root := storeWithParity(t)
	write(t, root, "primitives/northstars/security.yml", validNorthStar)
	write(t, root, "AGENTS.md", "1. See `store/rows-keep-order`.\n")
	return root
}

func coverExample(t *testing.T, root, owner, rule string) {
	t.Helper()
	write(t, root, "AGENTS.md", "1. See `"+rule+"`.\n")
	write(t, root, "primitives/northstars/architecture.yml", `northstar: architecture
summary: Make project rules discoverable.
when: [editing]
covers: [`+owner+`]
decisions:
  - id: guide
    date: 2026-12-20
    status: accepted
    decision: Cite rules in the guide.
    rejected:
      - option: Repeat the rules.
        why: Copies drift.
`)
}

func strictFixture(t *testing.T) string {
	t.Helper()
	root := coveredStore(t)
	write(t, root, "primitives/store/query/primitive.yml", `primitive: store.query
summary: Query rows.
code: [pkg/store/store.go]
invariants:
  - id: small
    rule: Keep queries small.
    judge: Does this query load every row?
`)
	write(t, root, "AGENTS.md", "1. Use `pkg/store`, see `security/fail-closed`.\r\n2. Keep `store.query/small`, `store/rows-keep-order`.\r\n")
	write(t, root, "CLAUDE.md", "@AGENTS.md\r\n")
	return root
}

func TestStrictPolicies(t *testing.T) {
	for _, tc := range []struct{ name, file, data, want string }{
		{"missing guide", "AGENTS.md", "", "AGENTS.md"},
		{"missing citations", "AGENTS.md", "# Build\n", "no invariant"},
		{"unknown owner", "AGENTS.md", "1. See `unknown/policy`.\n", "unknown/policy"},
		{"unknown rule", "AGENTS.md", "1. See `store.query/not-real`.\n", "store.query/not-real"},
		{"not a rule", "AGENTS.md", "1. See `security/fail-closed-default`.\n", "security/fail-closed-default"},
		{"diverged guide", "CLAUDE.md", "@AGENTS.md\nNew rules.\n", "only @AGENTS.md"},
		{"waiting twin", "primitives/store/primitive.yml", validPrimitive, "waits to be merged"},
		{"uncovered", "primitives/db/primitive.yml", "primitive: db\nsummary: Data.\ncode: [pkg/heavy/]\n", "no north star"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := strictFixture(t)
			if tc.data == "" {
				if err := os.Remove(filepath.Join(root, tc.file)); err != nil {
					t.Fatal(err)
				}
			} else {
				write(t, root, tc.file, tc.data)
			}
			if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, tc.want) {
				t.Errorf("default lint should report %q, got %q", tc.want, got)
			}
			write(t, root, ConfigFile, projectSettings("strict: false"))
			if out := lint(t, root); len(out) != 0 {
				t.Errorf("explicit opt-out: %v", out)
			}
		})
	}
}

func TestStrictInheritedCoverageAndGuide(t *testing.T) {
	root := strictFixture(t)
	if got := lint(t, root); len(got) != 0 {
		t.Fatal(got)
	}
	write(t, root, "AGENTS.md", "1. Keep rows in order.\r\n   See `store/rows-keep-order`.\r\n")
	if got := lint(t, root); len(got) != 0 {
		t.Errorf("wrapped reference: %v", got)
	}
	write(t, root, "AGENTS.md", "1. Change `pkg/store`\n   following `store/rows-keep-order`.\n2. Also see `store/rows-keep-order`.")
	if got := lint(t, root); len(got) != 0 {
		t.Errorf("mistook an intermediate package path for a citation: %v", got)
	}
	write(t, root, "AGENTS.md", "1. See `store/rows-keep-order`\n   and `store/gone`.")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "AGENTS.md:2: store/gone") {
		t.Errorf("missed a citation after an earlier reference: %s", got)
	}
	write(t, root, "AGENTS.md", "1. See `store/rows-keep-order`.\n2. See\n   `store/gone`.\n")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "AGENTS.md:3: store/gone") {
		t.Errorf("missing broken reference on the continuation line: %s", got)
	}
	write(t, root, "AGENTS.md", "1. No reference here.\n\n   `store/rows-keep-order`.\n")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "no invariant") {
		t.Errorf("accepted a reference outside the list: %s", got)
	}
	write(t, root, "AGENTS.md", "1. See `store/rows-keep-order`.\n")
	if err := os.Remove(filepath.Join(root, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if got := lint(t, root); len(got) != 0 {
		t.Errorf("projects without Claude: %v", got)
	}
	empty := t.TempDir()
	write(t, empty, "primitives/.gitkeep", "")
	write(t, empty, ConfigFile, projectSettings("owned_go: [.]"))
	if got := strings.Join(lint(t, empty), "\n"); !strings.Contains(got, "no primitive") {
		t.Errorf("empty registry: %s", got)
	}
}

// oneFileFS is an fs.FS with one file added or replaced.
type oneFileFS struct {
	fs.FS
	name, src string
}

func (o oneFileFS) Open(name string) (fs.File, error) {
	if name == o.name {
		return fstest.MapFS{name: {Data: []byte(o.src)}}.Open(name)
	}
	return o.FS.Open(name)
}

// TestWhereSelectorsReachTheViolation changes one file into code that breaks a
// judged rule and wants the rule's question asked about that file.
//
//gofastr:test-reads primitives/
func TestWhereSelectorsReachTheViolation(t *testing.T) {
	c, findings, err := Load("../..")
	if err != nil || len(findings) != 0 {
		t.Fatalf("load: err=%v findings=%v", err, findings)
	}
	defer c.Close()
	repo := c.fsys
	for _, tc := range []struct{ invariant, name, file, src string }{
		{"pagination/offset-math-goes-through-offsetforpage", "limit field", "battery/admin/x.go",
			"package admin\n\nfunc f(page, limit int) opts { return opts{Limit: limit, Skip: (page - 1) * limit} }\n"},
		{"pagination/offset-math-goes-through-offsetforpage", "size first", "battery/sitesearch/x.go",
			"package sitesearch\n\nfunc f(q query, size int) int { return size * q.Page }\n"},
		{"pagination/offset-math-goes-through-offsetforpage", "builder call", "framework/crud/x.go",
			"package crud\n\nfunc f(b builder, n int) { b.Offset(n) }\n"},
		{"app.serve.lifecycle/registration-rechecks-under-the-lock", "append without whileLive", "framework/lifecycle/x.go",
			"package lifecycle\n\nfunc (lc *Lifecycle) Early(d Drainer) { lc.drainers = append(lc.drainers, d) }\n"},
		{"app.serve.lifecycle/registration-rechecks-under-the-lock", "checker without whileLive", "framework/lifecycle/x.go",
			"package lifecycle\n\nfunc (lc *Lifecycle) Early(h HealthChecker) { lc.checkers = append(lc.checkers, h) }\n"},
		{"widget/ephemeral-surfaces-never-deep-link", "exported toast field", "core-ui/widget/x.go",
			"package widget\n\nfunc f(d *Definition, r *http.Request) { d.OpenToast = r.FormValue(\"t\") }\n"},
		{"widget/ephemeral-surfaces-never-deep-link", "exported dropdown field", "core-ui/widget/x.go",
			"package widget\n\nfunc f(d *Definition) { d.Href = \"?open=\" + d.DropdownID }\n"},
		{"mcp.tools/request-meta-never-logged", "value handed to a helper", "core/mcp/toolargs.go",
			"package mcp\n\nfunc f(meta map[string]any) error { return fmt.Errorf(\"bad call %v\", meta) }\n"},
		{"ui/option-variables-only-at-boundaries", "style declaration", "framework/ui/x.go",
			"package ui\n\nvar d = style.Declaration{Name: \"--fui-button-radius\", Value: \"0\"}\n"},
		{"desktop.platform.ffi/callers-keep-go-memory-alive", "through the linux call wrapper", "battery/desktop/linux/x.go",
			"package linux\n\nfunc f(event uintptr) { var x float64; call(sym, event, uintptr(unsafe.Pointer(&x))) }\n"},
		{"desktop.platform.ffi/any-thread-callbacks-stay-off-the-ui", "body away from its registration", "battery/desktop/macos/shell_darwin_notify.go",
			"package macos\n\nfunc bridgeWillPresentNotification(a *ffi.Args) uintptr { return objc.Send(win, objc.Sel(\"display\")) }\n"},
		{"outbox.legacy/reads-drain-before-writes", "update without a context", "framework/outbox/time_compat.go",
			"package outbox\n\nfunc f(tx *sql.Tx) { tx.Exec(\"UPDATE outbox SET created_at = ?\") }\n"},
		{"testdb.pgtest/unused-dsn-connects-late", "ping under BaseDSN", "internal/pgtest/x.go",
			"package pgtest\n\nfunc warm(db *sql.DB) { PingRetry(db, 1, 0, 0) }\n"},
	} {
		t.Run(tc.invariant+"/"+tc.name, func(t *testing.T) {
			c.fsys = oneFileFS{FS: repo, name: tc.file, src: tc.src}
			for _, check := range c.Checks([]string{tc.file}) {
				if check.Primitive+"/"+check.Invariant == tc.invariant {
					return
				}
			}
			t.Errorf("changing %s this way asks no question for %s:\n%s", tc.file, tc.invariant, tc.src)
		})
	}
}

// TestChecksReachTheViolation breaks a rule in one real file and wants one of
// the rule's own checks to report it.
//
//gofastr:test-reads primitives/ *.go
func TestChecksReachTheViolation(t *testing.T) {
	c, findings, err := Load("../..")
	if err != nil || len(findings) != 0 {
		t.Fatalf("load: err=%v findings=%v", err, findings)
	}
	defer c.Close()
	for _, tc := range []struct{ invariant, name, file, old, new string }{
		{"access.store/lock-order", "another file of the package", "framework/access/decider.go", "",
			"\nfunc (s *GrantStore) x() {\n\ts.fanoutMu.Lock()\n\ts.transitionMu.Lock()\n\ts.transitionMu.Unlock()\n\ts.fanoutMu.Unlock()\n}\n"},
		{"admin.entities/write-routes-carry-the-entity", "patch route first", "battery/admin/entities.go",
			"\tr = crud.EntityRouter(r, e)\n", "\tr.Patch(rec, nil)\n\tr = crud.EntityRouter(r, e)\n"},
		{"app.modules/toggles-serialized", "dependents read before the lock", "framework/module.go",
			"mm.auditToggle(ctx, name, false)\n\t\t}\n\t}()\n\tmm.toggleMu.Lock()\n", "mm.auditToggle(ctx, name, false)\n\t\t}\n\t}()\n\t_ = mm.dependents(name)\n\tmm.toggleMu.Lock()\n"},
		{"cli.harness/mcp-logs-to-stderr-only", "cli.Info", "cmd/gofastr/internal/harnesscmd/harness_mcp.go",
			"\tdefer h.Shutdown()\n", "\tdefer h.Shutdown()\n\tcli.Info(\"serving\")\n"},
		{"scratchdir/root-never-opened", "walk of Root", "internal/scratchdir/scratchdir.go",
			"\treturn removeTree(dir)\n", "\t_ = filepath.Walk(filepath.Dir(dir), nil)\n\treturn removeTree(dir)\n"},
		{"telemetry.fixtures/seed-writes-through-root", "another helper", "internal/telemetry/telemetrytest/append.go", "",
			"\nfunc x(p string, b []byte) { _ = os.WriteFile(p, b, 0o600) }\n"},
		{"uihost.assets/variant-lock-before-registry", "another function", "framework/uihost/themevariant.go", "",
			"\nfunc (ds *UIHost) x() {\n\tds.variants.mu.Lock()\n\tregistry.EvictTheme(\"x\")\n\tds.variants.mu.Unlock()\n}\n"},
		{"uiregistry/package-lock-before-entry-lock", "another file of the package", "core-ui/registry/render.go", "",
			"\nfunc (e *Entry) x() {\n\te.mu.Lock()\n\tmu.Lock()\n\tmu.Unlock()\n\te.mu.Unlock()\n}\n"},
	} {
		t.Run(tc.invariant+"/"+tc.name, func(t *testing.T) {
			changed := replaceInRepoFile(t, c.fsys, tc.file, tc.old, tc.new)
			for _, spec := range repoCheckSpecs(t, c, tc.invariant) {
				if got := EvaluateCheck(c.fsys, spec, nil); len(got) != 0 {
					t.Fatalf("%s reports unchanged code: %v", spec.Op, got)
				}
				if len(EvaluateCheck(oneFileFS{FS: c.fsys, name: tc.file, src: changed}, spec, nil)) != 0 {
					return
				}
			}
			t.Errorf("no check of %s reports %s in %s", tc.invariant, tc.name, tc.file)
		})
	}
}

// replaceInRepoFile returns file with old replaced by text, or text appended
// when old is empty.
func replaceInRepoFile(t *testing.T, fsys fs.FS, file, old, text string) string {
	t.Helper()
	src, err := fs.ReadFile(fsys, file)
	if err != nil {
		t.Fatal(err)
	}
	if old == "" {
		return string(src) + text
	}
	if !strings.Contains(string(src), old) {
		t.Fatalf("%s no longer holds %q", file, old)
	}
	return strings.Replace(string(src), old, text, 1)
}

func repoCheckSpecs(t *testing.T, c *Registry, ref string) []CheckSpec {
	t.Helper()
	inv := c.Invariant(nil, ref)
	if inv == nil {
		t.Fatalf("invariant %s no longer exists", ref)
	}
	var specs []CheckSpec
	for _, e := range inv.EnforcedBy {
		if e.Kind != KindCheck {
			continue
		}
		spec, err := ParseCheckSpec(e.Ref)
		if err != nil {
			t.Fatal(err)
		}
		specs = append(specs, spec)
	}
	return specs
}
