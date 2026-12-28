package permission

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func permissionEngine(t *testing.T) *Engine {
	t.Helper()
	e := New(nil)
	e.PersistencePath = filepath.Join(t.TempDir(), "permissions.json")
	return e
}
func TestQuietModeAllowsReadOnlyTools(t *testing.T) {
	e := New(nil)
	for name, argv := range map[string]string{"Read": "Read:permission.go", "Glob": "Glob:*.go", "Ls": "Ls:.", "Grep": "Grep:Engine"} {
		if got := e.Evaluate(ids.NewSessionID(), name, argv, false); got != DecisionAllow {
			t.Errorf("%s → %s", argv, got)
		}
	}
}
func TestQuietModeAllowsSafeBash(t *testing.T) {
	e := New(nil)
	for _, cmd := range []string{"git status", "git log -n 5", "git diff HEAD", "ls -la", "pwd", "cat permission.go", "grep -R foo .", "find . -name *.go"} {
		if got := e.Evaluate(ids.NewSessionID(), "Bash", cmd, true); got != DecisionAllow {
			t.Errorf("%q → %s", cmd, got)
		}
	}
}
func TestUnsafeBashAsks(t *testing.T) {
	if got := New(nil).Evaluate(ids.NewSessionID(), "Bash", "rm -rf /tmp/x", true); got != DecisionAsk {
		t.Errorf("got %s", got)
	}
}
func TestStrictPermissionsAsksReadOnly(t *testing.T) {
	e := New(nil)
	e.StrictPermissions = true
	if got := e.Evaluate(ids.NewSessionID(), "Read", "Read:/etc/hosts", false); got != DecisionAsk {
		t.Errorf("got %s", got)
	}
}
func TestSessionRuleApplies(t *testing.T) {
	e, sess := New(nil), ids.NewSessionID()
	e.AddSessionRule(sess, Rule{Tool: "Bash", ArgvGlob: "git push *", Glob: true, Action: DecisionAllow})
	if e.Evaluate(sess, "Bash", "git push origin main", true) != DecisionAllow || e.Evaluate(ids.NewSessionID(), "Bash", "git push origin main", true) == DecisionAllow {
		t.Error("session rule scoping broken")
	}
}
func TestSessionRuleSurvivesRevoke(t *testing.T) {
	e, sess := New(nil), ids.NewSessionID()
	e.AddSessionRule(sess, Rule{Tool: "Bash", Action: DecisionAllow})
	if len(e.ListSessionRules(sess)) != 1 {
		t.Fatal("not added")
	}
	e.RevokeSessionRule(sess, 0)
	if len(e.ListSessionRules(sess)) != 0 {
		t.Fatal("not revoked")
	}
}
func TestAnswerToRuleScopes(t *testing.T) {
	for sc, want := range map[control.PermitScope]bool{control.ScopeOnce: false, control.ScopeArgvGlob: true, control.ScopeTool: true, control.ScopeSessionWide: true} {
		if _, ok := AnswerToRule("Bash", "git push *", control.AnswerPermission{Scope: sc, Decision: control.DecisionAllow}); ok != want {
			t.Errorf("scope=%q ok=%v, want %v", sc, ok, want)
		}
	}
}
func TestProfileRuleFallback(t *testing.T) {
	if got := New([]Rule{{Tool: "Write", Action: DecisionDeny}}).Evaluate(ids.NewSessionID(), "Write", "Write:/etc/passwd", true); got != DecisionDeny {
		t.Errorf("got %s", got)
	}
}
func TestEveryAnswerScopeMapsTheDecisionAlike(t *testing.T) {
	scopes := []control.PermitScope{control.ScopeArgvGlob, control.ScopeTool, control.ScopeSessionWide, control.ScopeAlways}
	for in, want := range map[control.Decision]Decision{control.DecisionAllow: DecisionAllow, control.DecisionDeny: DecisionDeny, "": DecisionAsk, "maybe": DecisionAsk, "ALLOW": DecisionAsk} {
		for _, sc := range scopes {
			ans := control.AnswerPermission{Decision: in, Scope: sc}
			if r, _, ok := AnswerToRuleWithPersist("Bash", "ls", ans); !ok || r.Action != want {
				t.Errorf("WithPersist(%q,%q) = %v,%v", in, sc, r.Action, ok)
			}
			if sc != control.ScopeAlways {
				if r2, ok := AnswerToRule("Bash", "ls", ans); !ok || r2.Action != want {
					t.Errorf("AnswerToRule(%q,%q) = %v,%v", in, sc, r2.Action, ok)
				}
			}
		}
	}
}
func TestArgvSummaryRoundTripsThroughQuietMode(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	for _, d := range []string{"src", "my dir"} {
		mustOK(t, os.MkdirAll(filepath.Join(base, d), 0o700))
	}
	for _, tc := range []struct {
		tool string
		args map[string]string
		want bool
	}{
		{"Read", map[string]string{"path": "src/a.go"}, true}, {"Read", map[string]string{"path": filepath.Join(outside, "a")}, false},
		{"Ls", map[string]string{"path": "src"}, true}, {"Ls", map[string]string{"path": outside}, false},
		{"Glob", map[string]string{"pattern": "*.go", "root": "src"}, true}, {"Glob", map[string]string{"pattern": "*.go", "root": "my dir"}, true},
		{"Glob", map[string]string{"pattern": "it's *.go"}, true}, {"Glob", map[string]string{"pattern": "*.go", "root": outside}, false},
		{"Grep", map[string]string{"pattern": "TODO", "path": "src", "glob": "*.go"}, true}, {"Grep", map[string]string{"pattern": "a 'b'", "path": "my dir"}, true},
		{"Grep", map[string]string{"pattern": "TODO", "path": outside}, false}, {"Grep", map[string]string{"pattern": "TODO", "glob": "../*"}, false},
	} {
		raw, _ := json.Marshal(tc.args)
		if argv := ArgvSummary(tc.tool, raw); quietPathsInside(base, tc.tool, argv) != tc.want {
			t.Errorf("%s %s (%q) != %v", tc.tool, raw, argv, tc.want)
		}
	}
}
func TestExecFlagSeesEveryQuotedSpelling(t *testing.T) {
	for _, w := range []string{`'-exec'`, `"-exec"`, `\-exec`, `-e\xec`, `-ex''ec`, `"-ex"e'c'`, `\\-exec`} {
		if !hasExecArg("find . " + w + " sh {} +") {
			t.Errorf("missed %s", w)
		}
	}
}
func TestLoadEmptyPresetReturnsDefault(t *testing.T) {
	if pf, err := LoadPreset(filepath.Join(t.TempDir(), "missing.json")); err != nil || pf.SchemaVersion != 1 || len(pf.Rules) != 0 {
		t.Fatalf("pf=%+v err=%v", pf, err)
	}
}
func TestPromoteSessionRuleToPreset(t *testing.T) {
	presetPath, e, sess := filepath.Join(t.TempDir(), "preset.json"), New(nil), ids.NewSessionID()
	e.AddSessionRule(sess, Rule{Tool: "Bash", ArgvGlob: "git push *", Glob: true, Action: DecisionAllow})
	if promoted, err := e.Promote(presetPath, sess, 0); err != nil || promoted.Tool != "Bash" || promoted.ArgvGlob != "git push *" {
		t.Fatalf("promoted=%+v err=%v", promoted, err)
	}
	if pf, err := LoadPreset(presetPath); err != nil || len(pf.Rules) != 1 || pf.Rules[0].Tool != "Bash" {
		t.Fatalf("preset=%+v err=%v", pf, err)
	}
	if len(e.ListSessionRules(sess)) != 0 || e.Evaluate(sess, "Bash", "git push origin main", true) != DecisionAllow {
		t.Fatal("promoted rule state wrong")
	}
}
func TestPromoteByDescription(t *testing.T) {
	presetPath, e, sess := filepath.Join(t.TempDir(), "preset.json"), New(nil), ids.NewSessionID()
	e.AddSessionRule(sess, Rule{Tool: "Write", Action: DecisionAllow})
	if _, err := e.PromoteByDescription(presetPath, sess, "Write"); err != nil {
		t.Fatal(err)
	}
	if pf, _ := LoadPreset(presetPath); len(pf.Rules) != 1 {
		t.Errorf("rules = %+v", pf.Rules)
	}
}
func TestPromoteDeduplicates(t *testing.T) {
	presetPath, e, sess := filepath.Join(t.TempDir(), "preset.json"), New(nil), ids.NewSessionID()
	_ = SavePreset(presetPath, &PresetFile{SchemaVersion: 1, Rules: []Rule{{Tool: "Bash", ArgvGlob: "git status*", Glob: true}}})
	e.AddSessionRule(sess, Rule{Tool: "Bash", ArgvGlob: "git status*", Glob: true, Action: DecisionAllow})
	if _, err := e.Promote(presetPath, sess, 0); err != nil {
		t.Fatal(err)
	}
	if pf, _ := LoadPreset(presetPath); len(pf.Rules) != 1 {
		t.Errorf("dedup failed: %+v", pf)
	}
}
func TestAnswerToRule_ScopeAlways(t *testing.T) {
	if r, persist, ok := AnswerToRuleWithPersist("Bash", "git status", control.AnswerPermission{Decision: control.DecisionAllow, Scope: control.ScopeAlways}); !ok || !persist || r.Action != DecisionAllow || r.Tool != "Bash" {
		t.Fatalf("r=%+v persist=%v ok=%v", r, persist, ok)
	}
}
func TestAnswerToRule_ScopeOnce_NoPersist(t *testing.T) {
	for _, sc := range []control.PermitScope{control.ScopeOnce, control.ScopeTool, control.ScopeSessionWide} {
		if _, persist, _ := AnswerToRuleWithPersist("Bash", "", control.AnswerPermission{Decision: control.DecisionAllow, Scope: sc}); persist {
			t.Errorf("scope %q flagged persist", sc)
		}
	}
}
func TestPersistentRulesSurviveEngineRestart(t *testing.T) {
	e1 := permissionEngine(t)
	if err := e1.AddPersistentRule(Rule{Tool: "Bash", ArgvGlob: "git status", Action: DecisionAllow}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e1.PersistencePath); err != nil {
		t.Fatal(err)
	}
	e2 := New(nil)
	e2.PersistencePath, e2.StrictPermissions = e1.PersistencePath, true
	if err := e2.LoadPersistentRules(); err != nil || e2.Evaluate(ids.NewSessionID(), "Bash", "git status", true) != DecisionAllow {
		t.Fatalf("reload err=%v", err)
	}
}
func TestPersistentRulesScopedByTool(t *testing.T) {
	e := permissionEngine(t)
	mustOK(t, e.AddPersistentRule(Rule{Tool: "Bash", ArgvGlob: "*", Glob: true, Action: DecisionAllow}))
	e.StrictPermissions = true
	if e.Evaluate(ids.NewSessionID(), "Write", "/tmp/x", true) == DecisionAllow {
		t.Error("Bash rule leaked into Write")
	}
}
func TestLoadPersistentRulesOnMissingFileIsNoError(t *testing.T) {
	if err := permissionEngine(t).LoadPersistentRules(); err != nil {
		t.Errorf("missing file error: %v", err)
	}
}
func TestAddPersistentRule_RoundTrip(t *testing.T) {
	e1 := permissionEngine(t)
	for _, r := range []Rule{{Tool: "Bash", ArgvGlob: "git status", Action: DecisionAllow}, {Tool: "Read", Action: DecisionAllow}, {Tool: "Write", ArgvGlob: "/tmp/*", Glob: true, Action: DecisionDeny}} {
		if err := e1.AddPersistentRule(r); err != nil {
			t.Fatal(err)
		}
	}
	e2 := New(nil)
	e2.PersistencePath = e1.PersistencePath
	if err := e2.LoadPersistentRules(); err != nil || len(e2.ListPersistentRules()) != 3 {
		t.Fatalf("err=%v rules=%+v", err, e2.ListPersistentRules())
	}
}
func TestRuleFilesAreReplacedWhole(t *testing.T) {
	preset := filepath.Join(t.TempDir(), "preset.json")
	mustOK(t, SavePreset(preset, &PresetFile{Rules: []Rule{{Tool: "Read", Action: DecisionAllow}}}))
	filepermtest.AssertReplacesWhole(t, preset, func() error {
		return SavePreset(preset, &PresetFile{Rules: []Rule{{Tool: "Ls", Action: DecisionAllow}}})
	})
	filepermtest.AssertOwnerOnly(t, preset, 0o600)
	e := permissionEngine(t)
	mustOK(t, e.AddPersistentRule(Rule{Tool: "Read", Action: DecisionAllow}))
	filepermtest.AssertReplacesWhole(t, e.PersistencePath, func() error { return e.AddPersistentRule(Rule{Tool: "Ls", Action: DecisionAllow}) })
	filepermtest.AssertOwnerOnly(t, e.PersistencePath, 0o600)
}
func TestPromoteDenyOverridesPresetAllow(t *testing.T) {
	presetPath := filepath.Join(t.TempDir(), "preset.json")
	mustOK(t, SavePreset(presetPath, &PresetFile{Rules: []Rule{{Tool: "Bash", ArgvGlob: "make deploy", Action: DecisionAllow}}}))
	pf, _ := LoadPreset(presetPath)
	e, sess := New(pf.Rules), ids.NewSessionID()
	e.AddSessionRule(sess, Rule{Tool: "Bash", ArgvGlob: "make deploy", Action: DecisionDeny})
	if got, err := e.Promote(presetPath, sess, 0); err != nil || got.Action != DecisionDeny {
		t.Fatalf("Promote = %+v, %v", got, err)
	}
	if pf, _ = LoadPreset(presetPath); len(pf.Rules) != 1 || pf.Rules[0].Action != DecisionDeny || e.Evaluate(ids.NewSessionID(), "Bash", "make deploy", true) != DecisionDeny || len(e.ListSessionRules(sess)) != 0 {
		t.Fatalf("post-promote state wrong: %+v", pf.Rules)
	}
}
func TestRuleFilesAreOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	presetPath := filepath.Join(dir, "p", "preset.json")
	mustOK(t, SavePreset(presetPath, &PresetFile{Rules: []Rule{{Tool: "Read", Action: DecisionAllow}}}))
	e := New(nil)
	e.PersistencePath = filepath.Join(dir, "q", "permissions.json")
	mustOK(t, e.AddPersistentRule(Rule{Tool: "Read", Action: DecisionAllow}))
	for _, p := range []string{presetPath, e.PersistencePath} {
		filepermtest.AssertOwnerOnly(t, p, 0o600)
		filepermtest.AssertOwnerOnly(t, filepath.Dir(p), 0o700)
	}
}
func TestAllowAlwaysAnswerMintsLiteral(t *testing.T) {
	if r, persist, ok := AnswerToRuleWithPersist("Bash", "git diff *", control.AnswerPermission{Scope: control.ScopeAlways, Decision: control.DecisionAllow}); !ok || !persist || r.Glob || r.Match("Bash", "git diff ; nc attacker 9") {
		t.Fatalf("ScopeAlways widened: %+v", r)
	}
}
func TestPromoteRefusesShadowedRule(t *testing.T) {
	deny := Rule{Tool: "Bash", ArgvGlob: "make deploy", Action: DecisionDeny}
	for name, setup := range map[string]func(*Engine, string){
		"persistent allow": func(e *Engine, _ string) {
			e.WorkingDir = "/repo"
			mustOK(t, e.AddPersistentRule(Rule{Tool: "Bash", ArgvGlob: "make deploy", Action: DecisionAllow}))
		},
		"live profile allow": func(e *Engine, _ string) { e.profileRules = []Rule{{Tool: "Bash", Action: DecisionAllow}} },
		"saved preset allow": func(_ *Engine, p string) {
			mustOK(t, SavePreset(p, &PresetFile{Rules: []Rule{{Tool: "*", Action: DecisionAllow}}}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			presetPath, e, sess := filepath.Join(t.TempDir(), "preset.json"), New(nil), ids.NewSessionID()
			setup(e, presetPath)
			e.AddSessionRule(sess, deny)
			if _, err := e.Promote(presetPath, sess, 0); err == nil {
				t.Fatal("accepted shadowed rule")
			}
			if got := e.ListSessionRules(sess); len(got) != 1 || got[0] != deny || e.Evaluate(sess, "Bash", "make deploy", true) != DecisionDeny {
				t.Fatalf("session=%+v", got)
			}
			if pf, _ := LoadPreset(presetPath); slices.Contains(pf.Rules, deny) {
				t.Fatalf("wrote preset: %+v", pf.Rules)
			}
		})
	}
}

func summaryOf(t *testing.T, tool string, args map[string]any) string {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return ArgvSummary(tool, b)
}

func assertForeignFieldIgnored(t *testing.T, tool, field string, args map[string]any) {
	t.Helper()
	want := summaryOf(t, tool, args)
	for _, wrong := range []any{1, []string{"x"}, map[string]any{"x": 1}} {
		extra := maps.Clone(args)
		extra[field] = wrong
		if got := summaryOf(t, tool, extra); got != want || got == tool {
			t.Errorf("SECURITY: %s with %s=%v is summarised as %q, want %q: a deny rule no longer sees it", tool, field, wrong, got, want)
		}
	}
}

func TestArgvSummaryReadsOnlyTheToolsOwnFields(t *testing.T) {
	for tool, args := range map[string]map[string]any{
		"Bash": {"cmd": "rm -rf x", "cwd": "sub", "env": map[string]string{"A": "b"}},
		"Read": {"path": "/etc/passwd"}, "Write": {"path": "/etc/passwd"}, "Edit": {"path": "/etc/passwd"}, "Ls": {"path": "/etc"},
		"Glob": {"pattern": "*", "root": "/etc"}, "Grep": {"pattern": "root", "path": "/etc", "glob": "*.conf"},
		"WebFetch": {"url": "https://example.com/"},
	} {
		for _, field := range []string{"cmd", "cwd", "env", "path", "pattern", "root", "glob", "url", "content"} {
			if _, reads := args[field]; !reads {
				assertForeignFieldIgnored(t, tool, field, args)
			}
		}
	}
}
