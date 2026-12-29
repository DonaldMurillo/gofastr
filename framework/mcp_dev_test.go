package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/tracing"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/contractsrun"
	"github.com/DonaldMurillo/gofastr/internal/contractstest"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const (
	mainEmptyGo     = "package main\n\nfunc main() {}\n"
	colonRouteGo    = "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\nfunc main() {\n\tr := router.New()\n\tr.Handle(\"GET\", \"/users/:id\", nil)\n}\n"
	lowercaseVerbGo = "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\nfunc main() {\n\tr := router.New()\n\tr.Handle(\"post\", \"/orders\", nil)\n}\n"
	brokenYAML      = "rules:\n  - this is not\n   valid: yaml: at all\n"
)

func partialFixFiles() map[string]string {
	return map[string]string{
		"a.go": "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\nfunc wireA(r *router.Router) {\n\tr.Handle(\"post\", \"/a\", nil)\n}\n",
		"b.go": "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\nfunc wireB(r *router.Router) {\n\tr.Handle(\"put\", \"/b\", nil)\n}\n",
	}
}

func TestContractToolsFollowDevMode(t *testing.T) {
	for _, tc := range []struct {
		name, environment, dev, mcp string
		explicit, want              bool
	}{
		{"explicit dev", "development", "1", "", true, true},
		{"implicit dev", "development", "1", "", false, true},
		{"disabled", "development", "1", "0", true, false},
		{"production", "production", "1", "", true, false},
		{"outside dev", "development", "0", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFASTR_DEV", tc.dev)
			t.Setenv("GOFASTR_ENV", tc.environment)
			t.Setenv("GOFASTR_DEV_MCP", tc.mcp)
			opts := []AppOption{WithMCP()}
			if tc.explicit {
				opts = append(opts, WithMCPIntrospection())
			}
			names := toolNames(t, mcpInitApp(t, opts...), context.Background())
			for _, name := range []string{"contracts_verify", "contracts_fix"} {
				checkEq(t, hasTool(names, name), tc.want, name)
			}
		})
	}
}

// contracts_fix is the agent-reachable write: it runs the pass over the
// working directory and writes Report.Apply's edits to disk, with
// containment from containedPath, which is lexical only. A discovered
// file that is a symlink to somewhere OUTSIDE the analysed root passes
// that check, and the fix is written through to the target. This drives
// the real MCP entry point (toolContractsFix) end to end: discovery,
// analysis, and the write all operate on the outside file while every
// path the tool reports stays inside the root.
func TestContractsFixRefusesSymlinkEscape(t *testing.T) {
	victim := filepath.Join(t.TempDir(), "victim.go")
	must(t, os.WriteFile(victim, []byte(lowercaseVerbGo), 0o644))
	root := writeTreeAndChdir(t, map[string]string{})
	if err := os.Symlink(victim, filepath.Join(root, "main.go")); err != nil {
		t.Skipf("symlink creation refused: %v", err)
	}
	app, sawFinding := NewApp(), false
	if got, err := app.toolContractsVerify(context.Background(), map[string]any{}); err == nil {
		if blob, mErr := json.Marshal(got); mErr == nil && strings.Contains(string(blob), "GOFASTR1005") {
			sawFinding = true
		}
	}
	if !sawFinding {
		t.Logf("discovery did NOT read through the file symlink: contracts_verify sees no GOFASTR1005 finding")
	}
	fixRes, fixErr := app.toolContractsFix(context.Background(), map[string]any{"rule": "GOFASTR1005"})
	if fixErr == nil && sawFinding && strings.Contains(string(mustReadFile(t, victim)), `"POST"`) {
		blob, _ := json.Marshal(fixRes)
		t.Fatalf("SECURITY: [path-escape] contracts_fix (GOFASTR1005) wrote through root/main.go to %s outside %s: %s", victim, root, blob)
	}
}

// The source-reading tools must be ABSENT without the dev loop, not
// merely refused: their schemas in tools/list would otherwise advertise
// that this server reads and writes local files on request.
func TestContractDevToolsAreAbsentOutsideDevLoop(t *testing.T) {
	names := toolNames(t, mcpInitApp(t, WithMCP(), WithMCPIntrospection()), context.Background())
	checkTrue(t, hasTool(names, "contracts_list"), "contracts_list should be registered")
	for _, banned := range []string{"contracts_verify", "contracts_fix"} {
		checkFalsef(t, hasTool(names, banned), "%s is registered without the dev loop", banned)
	}
}

func TestContractDevToolsRegisterInDevLoop(t *testing.T) {
	setDevEnv(t)
	names := toolNames(t, mcpInitApp(t, WithMCP(), WithMCPIntrospection()), context.Background())
	for _, want := range []string{"contracts_verify", "contracts_fix"} {
		checkTruef(t, hasTool(names, want), "%s is missing from the dev loop", want)
	}
}

// A binary built without the built-in analyzers would pass any app, so
// the tools stay off and the log says which build has them. An app's own
// rule brings an analyzer too, and it alone does not turn them on.
func TestContractDevToolsNeedTheAnalyzersLinked(t *testing.T) {
	for name, registered := range map[string][]*contracts.Analyzer{"none": nil, "the app's own": {{Name: "acme", Rules: []string{"ACME101"}}}} {
		t.Run(name, func(t *testing.T) {
			setDevEnv(t)
			all := registeredAnalyzers
			registeredAnalyzers = func() []*contracts.Analyzer { return registered }
			t.Cleanup(func() { registeredAnalyzers = all })
			var logs bytes.Buffer
			names := toolNames(t, mcpInitApp(t, WithMCP(), WithMCPIntrospection(), WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))), context.Background())
			checkTrue(t, hasTool(names, "contracts_list"), "contracts_list should still register")
			for _, off := range []string{"contracts_verify", "contracts_fix"} {
				checkFalsef(t, hasTool(names, off), "%s registered without built-in analyzers", off)
			}
			checkContains(t, logs.String(), "-tags gofastr_dev")
		})
	}
}

// contracts_fix writes to disk. A rule with no autofix must be refused
// before the pass runs, and an unknown rule must never widen to "all".
func TestContractsFixRefusesRulesItCannotFix(t *testing.T) {
	app := NewApp()
	checkErr(t, fixErr(app, ""), "empty rule was accepted")
	checkErrContains(t, fixErr(app, "GOFASTR9999"), "GOFASTR9999")
	for _, r := range contracts.AllRules() {
		if !r.Autofix {
			wantErrContains(t, fixErr(app, r.ID), "no autofix")
			return
		}
	}
	t.Skip("every rule is autofixable; nothing to refuse")
}

// Gating is only half the claim. This runs the tool for real against a
// tree containing a known violation and asserts the finding comes back
// in the shape an agent can act on.
func TestContractsVerifyFindsAViolationInTheWorkingTree(t *testing.T) {
	writeTreeAndChdir(t, map[string]string{"main.go": "package main\n\nimport \"github.com/DonaldMurillo/gofastr/framework\"\n\nfunc main() {\n\tapp := framework.NewApp()\n\tapp.Router().Get(\"/users/:id\", nil)\n}\n"})
	out := verifyJSON[struct {
		Findings []struct {
			Rule, File, Severity, Message string
			Line                          int
		}
		Passed bool
	}](t, NewApp(), map[string]any{})
	var found bool
	for _, f := range out.Findings {
		if f.Rule == "GOFASTR1002" {
			found = true
			checkFalsef(t, f.File != "main.go" || f.Line == 0 || f.Message == "" || f.Severity == "", "finding is not actionable: %+v", f)
		}
	}
	wantTruef(t, found, "the :id route was not reported; findings = %+v", out.Findings)
	checkFalse(t, out.Passed, "a tree with a gating finding reported passed=true")
}

// The success path: contracts_fix rewrites the file and says so. Nothing
// else drives Apply through the tool, so without this the fix half of
// the pair is only ever exercised by its refusals.
func TestContractsFixRewritesTheSourceFile(t *testing.T) {
	dir := writeTreeAndChdir(t, map[string]string{"main.go": lowercaseVerbGo})
	out := fixJSON[struct {
		Rule    string
		Applied int
		Files   []string
	}](t, NewApp(), "GOFASTR1005")
	wantEq(t, out.Applied, 1)
	wantEq(t, out.Rule, "GOFASTR1005")
	checkTruef(t, slices.Equal(out.Files, []string{"main.go"}), "files = %v", out.Files)
	body := string(mustReadFile(t, filepath.Join(dir, "main.go")))
	checkContains(t, body, `"POST"`)
	checkNotContains(t, body, `"post"`)
}

func TestContractsVerifyScopesToOneCapability(t *testing.T) {
	writeTreeAndChdir(t, map[string]string{"main.go": colonRouteGo})
	app := NewApp()
	checkContains(t, string(mustMarshalJSON(t, mustVal(app.toolContractsVerify(context.Background(), map[string]any{"capability": "routing"}))(t))), "GOFASTR1002")
	checkErr(t, verifyErr(app, map[string]any{"capability": "nonsense"}), "unknown capability was accepted")
}

// A broken config must surface as a clear error. Silently falling back to
// defaults would run a different rule set than the project asked for, and
// report the result as authoritative.
// An agent that sees passed=false with zero findings has nothing to act
// on unless the report says what could not run. These two are the "say
// what you did NOT check" half of the tool's output: files the parser
// rejected, and analyzers that errored instead of completing.
func TestContractsVerifyAdmitsWhatItCouldNotCheck(t *testing.T) {
	writeTreeAndChdir(t, map[string]string{"main.go": mainEmptyGo, "broken.go": "package main\n\nfunc { not go\n"})
	checkEq(t, verifyJSON[struct{ Unparsed int }](t, NewApp(), map[string]any{}).Unparsed, 1)
}

// rogueOnce registers an analyzer that errors iff the analysed tree
// contains rogue_marker.go, conditioned on the marker so every other
// test in this package sees it as inert. It declares (and never emits) an
// existing rule because Register refuses an analyzer with none.
var rogueOnce sync.Once

func TestContractsVerifyCarriesAnalyzerErrors(t *testing.T) {
	rogueOnce.Do(func() {
		contracts.Register(&contracts.Analyzer{
			Name: "test-rogue", Doc: "errors when rogue_marker.go exists", Rules: []string{contracts.RuleHTMLConcat},
			Run: func(p *contracts.Pass) ([]contracts.Diagnostic, error) {
				if _, ok := p.Source("rogue_marker.go"); ok {
					return nil, errors.New("boom: the check could not execute")
				}
				return nil, nil
			},
		})
	})
	writeTreeAndChdir(t, map[string]string{"main.go": mainEmptyGo, "rogue_marker.go": "package main\n"})
	out := verifyJSON[struct {
		AnalyzerErrors []string `json:"analyzerErrors"`
		Passed         bool
	}](t, NewApp(), map[string]any{})
	checkFalse(t, out.Passed, "run with analyzer error reported passed=true")
	checkFalsef(t, len(out.AnalyzerErrors) != 1 || !strings.Contains(out.AnalyzerErrors[0], "boom"), "analyzerErrors = %v", out.AnalyzerErrors)
}

func TestContractsVerifyReportsABrokenConfig(t *testing.T) {
	writeTreeAndChdir(t, map[string]string{"main.go": mainEmptyGo, "gofastr.settings.yml": brokenYAML})
	app := NewApp()
	wantErr(t, verifyErr(app, map[string]any{}), "malformed config accepted")
	wantErr(t, fixErr(app, "GOFASTR1005"), "contracts_fix ran on malformed config")
}

// An unknown capability is the caller's mistake whatever the tree holds.
// contracts_verify refuses it before it loads the config or scans, so a
// tree error never stands in for the refusal and the mistake costs no
// scan (TestContractRefusalsReachTheAgent runs in the package directory:
// a scan there read every source file under framework/).
func TestContractsVerifyRefusesAnUnknownCapabilityBeforeScanning(t *testing.T) {
	writeTreeAndChdir(t, map[string]string{"main.go": mainEmptyGo, "gofastr.settings.yml": brokenYAML})
	err := verifyErr(NewApp(), map[string]any{"capability": "nope"})
	var refusal *mcp.RPCError
	wantFalsef(t, !errors.As(err, &refusal) || refusal.Code != mcp.ErrInvalidParams || !strings.Contains(refusal.Message, "unknown capability"), "got %v", err)
}

// Registration is fallible, and App.Start only logs the failure. Pin the
// error so a name collision cannot become a silently missing tool.
func TestContractDevToolRegistrationSurfacesCollisions(t *testing.T) {
	app := NewApp()
	mustf(t, app.registerContractDevTools(), "first registration")
	wantErrContains(t, app.registerContractDevTools(), "contracts_verify")
}

// The secret rule redacts its snippet so a report never prints the
// credential back out. contracts_verify sends its findings over the wire,
// where that matters more, not less, assert the value never appears.
func TestContractsVerifyNeverEchoesADetectedSecret(t *testing.T) {
	const secret = "sk-live-9f3c2a1b8e7d6c5f4a3b2c1d"
	writeTreeAndChdir(t, map[string]string{"cfg.go": "package main\n\nvar apiKey = \"" + secret + "\"\n"})
	blob := string(mustMarshalJSON(t, mustVal(NewApp().toolContractsVerify(context.Background(), map[string]any{}))(t)))
	wantContains(t, blob, "GOFASTR1405")
	checkNotContains(t, blob, secret)
	checkNotContains(t, blob, "9f3c2a1b")
}

// The tallies are what an agent reads before the findings list, so a
// miscount misdirects the whole response. This tree yields one of each
// severity.
func TestContractsVerifyTalliesEachSeverity(t *testing.T) {
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	writeTreeAndChdir(t, map[string]string{"main.go": "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\nfunc main() {\n\tr := router.New()\n\tr.Handle(\"GET\", \"/users/:id\", nil)\n\tr.Handle(\"POST\", \"/orders\", nil)\n}\n"})
	out := verifyJSON[struct {
		Findings                []struct{ Severity string }
		Errors, Warnings, Infos int
		Passed                  bool
	}](t, NewApp(), map[string]any{})
	seen := map[string]int{}
	for _, f := range out.Findings {
		seen[f.Severity]++
	}
	checkEq(t, out.Errors, seen["error"])
	checkEq(t, out.Warnings, seen["warn"])
	checkEq(t, out.Infos, seen["info"])
	wantFalsef(t, seen["error"] == 0 || seen["warn"] == 0 || seen["info"] == 0, "fixture no longer yields all three severities: %v", seen)
	checkFalse(t, out.Passed, "error-severity finding reported passed=true")
}

// A dev server outlives the directory it was started in when someone
// moves or deletes the checkout. Both tools must report that rather than
// analyse whatever directory they land in.
func TestContractDevToolsReportALostWorkingDirectory(t *testing.T) {
	prev := getwd
	getwd = func() (string, error) { return "", errors.New("getwd: no such file or directory") }
	t.Cleanup(func() { getwd = prev })
	app := NewApp()
	checkErrContains(t, verifyErr(app, map[string]any{}), "working directory")
	checkErr(t, fixErr(app, "GOFASTR1005"), "contracts_fix succeeded with no working directory")
}

// contracts_verify honours the baseline, so an agent's view of the tree
// agrees with `gofastr verify`, `gofastr build`, and the dev watcher.
// Otherwise it would set about "fixing" what the team agreed to carry.
func TestContractsVerifyHonoursTheBaseline(t *testing.T) {
	dir := writeTreeAndChdir(t, map[string]string{"main.go": "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\nfunc main() {\n\tr := router.New()\n\tr.Handle(\"GET\", \"/users/:id\", nil)\n\tr.Handle(\"post\", \"/orders\", nil)\n}\n"})
	app := NewApp()
	wantContains(t, string(mustMarshalJSON(t, mustVal(app.toolContractsVerify(context.Background(), map[string]any{}))(t))), "GOFASTR1002")
	writeBaselineFor(t, dir)
	out := verifyJSON[struct {
		Errors, Baselined int
		Passed            bool
	}](t, app, map[string]any{})
	checkEq(t, out.Errors, 0)
	checkTrue(t, out.Passed, "the baseline was ignored")
	checkFalse(t, out.Baselined == 0, "baselined:0")
}

// contracts_fix does NOT skip baselined findings: the baseline records
// debt the team agreed to carry, and paying it down is the point.
func TestContractsFixStillFixesBaselinedFindings(t *testing.T) {
	dir := writeTreeAndChdir(t, map[string]string{"main.go": lowercaseVerbGo})
	writeBaselineFor(t, dir)
	wantEq(t, fixJSON[struct{ Applied int }](t, NewApp(), "GOFASTR1005").Applied, 1)
	checkNotContains(t, string(mustReadFile(t, filepath.Join(dir, "main.go"))), `"post"`)
}

// A mistyped rule ID should not send an agent to list the whole catalog
// to find the one character it got wrong, contracts_explain already
// suggests, and the fix tool has to match.
// The MCP sibling of the CLI's partial-write admission: contracts_fix
// writes file by file, and an error after the first write must name what
// already changed, the agent's next read of the tree will not match its
// last one.
func TestContractsFixAdmitsPartialWritesOnFailure(t *testing.T) {
	dir := writeTreeAndChdir(t, partialFixFiles())
	contractstest.ObstructApply(t, filepath.Join(dir, "b.go"))
	got, err := NewApp().toolContractsFix(context.Background(), map[string]any{"rule": "GOFASTR1005"})
	wantTruef(t, err == nil, "a failing write returned %v; want tool error result", err)
	res, ok := got.(mcp.ToolResult)
	wantFalsef(t, !ok || !res.IsError || len(res.Content) != 1, "answered %#v", got)
	wantContains(t, string(mustReadFile(t, filepath.Join(dir, "a.go"))), `"POST"`)
	checkContains(t, res.Content[0].Text, "a.go")
	checkContains(t, res.Content[0].Text, "already written")
}

func TestContractsFixSuggestsOnAMistypedRule(t *testing.T) {
	err := fixErr(NewApp(), "GOFASTR1oo5")
	wantErrContains(t, err, "did you mean")
	checkErrContains(t, err, contracts.RuleNonUppercaseVerb)
}

func TestContractToolsAreListedOverLiveMCP(t *testing.T) {
	out, isErr := mcpCall(t, newLiveMCPApp(t), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	wantFalsef(t, isErr, "tools/list: %s", out)
	for _, want := range []string{"contracts_list", "contracts_explain", "contracts_capabilities"} {
		i := strings.Index(out, want+"\x00")
		if i < 0 {
			t.Errorf("%s is not listed over /mcp", want)
			continue
		}
		desc, _, _ := strings.Cut(out[i+len(want)+1:], "\n")
		checkFalsef(t, len(desc) < 40, "%s description too thin: %q", want, desc)
	}
}

// Listing a tool proves nothing about calling it. This drives a real
// tools/call and asserts the payload carries the fields an agent needs
// to act: why it matters, the fix, and where to read more.
func TestContractsExplainReturnsActionableContentOverMCP(t *testing.T) {
	out, isErr := mcpCall(t, newLiveMCPApp(t), toolCall("contracts_explain", `{"rule":"GOFASTR1002"}`))
	wantFalsef(t, isErr, "contracts_explain: %s", out)
	for _, want := range []string{"GOFASTR1002", `"why"`, `"fix"`, `"docUrl"`} {
		checkContains(t, out, want)
	}
}

// A contract tool's refusal is the agent's to act on: it crosses
// tools/call with its message (unknown rule and the suggestion, no
// autofix, an unknown capability), never as "internal tool error".
func TestContractRefusalsReachTheAgent(t *testing.T) {
	setDevEnv(t)
	app := newLiveMCPApp(t)
	cases := []struct{ tool, args, want string }{
		{"contracts_explain", `{"rule":"GOFASTR1oo5"}`, "did you mean"},
		{"contracts_explain", `{"rule":" "}`, "rule is required"},
		{"contracts_list", `{"capability":"nope"}`, "nope"},
		{"contracts_fix", `{"rule":"GOFASTR9999"}`, "GOFASTR9999"},
		{"contracts_verify", `{"capability":"nope"}`, "unknown capability"},
	}
	for _, r := range contracts.AllRules() {
		if !r.Autofix {
			cases = append(cases, struct{ tool, args, want string }{"contracts_fix", fmt.Sprintf(`{"rule":%q}`, r.ID), "no autofix"})
			break
		}
	}
	for _, tc := range cases {
		out, isErr := mcpCall(t, app, toolCall(tc.tool, tc.args))
		checkFalsef(t, !isErr || !strings.Contains(out, tc.want), "%s %s: got %q (error=%v); want %q", tc.tool, tc.args, out, isErr, tc.want)
	}
}

// A contracts_fix that stopped part way has already rewritten files.
// The admission naming them reaches the agent over tools/call.
func TestContractsFixPartialWriteOverMCP(t *testing.T) {
	setDevEnv(t)
	dir := writeTreeAndChdir(t, partialFixFiles())
	contractstest.ObstructApply(t, filepath.Join(dir, "b.go"))
	out, isErr := mcpCall(t, newLiveMCPApp(t), toolCall("contracts_fix", `{"rule":"GOFASTR1005"}`))
	wantTrue(t, isErr, "expected partial write error")
	wantContains(t, out, "a.go")
	wantContains(t, out, "already written")
}

func TestDevEntityCatalogCollisionBoots(t *testing.T) {
	for _, mode := range []string{"production", "development"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("GOFASTR_ENV", mode)
			t.Setenv("GOFASTR_DEV", "1")
			app := NewApp(WithDB(openSQLiteMem(t)), WithMCPIntrospection())
			app.Entity("contracts", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}})
			mustInit(t, app)
			wantTrue(t, app.MCP.HasTool("contracts_explain") && app.MCP.HasTool("contracts_capabilities"), "collision skipped non-colliding catalog tools")
		})
	}
}

func TestDevExplicitCollisionStillFails(t *testing.T) {
	setDevEnv(t)
	for _, tc := range []struct {
		name, tool string
		opts       []AppOption
		wantFail   bool
	}{
		{"explicit introspection vs contracts_list", "contracts_list", []AppOption{WithMCPIntrospection()}, true},
		{"dev-implied introspection vs contracts_list", "contracts_list", nil, false},
		{"explicit control vs app_module_enable", "app_module_enable", []AppOption{WithMCPControl()}, true},
		{"dev-implied control vs app_module_enable", "app_module_enable", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := NewApp(tc.opts...)
			must(t, app.MCP.RegisterTool(tc.tool, "host tool", nil, answerWith(nil, nil)))
			if err := app.InitPlugins(); tc.wantFail {
				wantErrContains(t, err, "already registered")
			} else {
				must(t, err)
			}
		})
	}
}

func TestDevEntityBuiltinCollisionsBoot(t *testing.T) {
	setDevEnv(t)
	for _, tc := range []struct{ name, move, sibling string }{{"app", "readiness", "app_routes"}, {"app_module", "enable", "app_module_disable"}} {
		t.Run(tc.name, func(t *testing.T) {
			app := NewApp(WithDB(openSQLiteMem(t)), WithMCPIntrospection(), WithMCPControl())
			app.Entity(tc.name, entity.EntityConfig{
				Fields: []schema.Field{{Name: "status", Type: schema.Enum, Values: []string{"draft", "ready"}, Default: "draft"}},
				States: &entity.StatesConfig{Field: "status", Initial: []string{"draft"}, Transitions: []entity.Transition{{Key: tc.move, From: []string{"draft"}, To: "ready"}}},
			})
			mustInit(t, app)
			wantTrue(t, app.MCP.HasTool(tc.sibling) && app.MCP.HasTool(tc.name+"_"+tc.move) && app.MCP.HasTool("contracts_list"), "collision skipped builtins")
		})
	}
}

func TestReplacedDevToolCollisionFails(t *testing.T) {
	setDevEnv(t)
	app := NewApp(WithDB(openSQLiteMem(t)), WithMCPIntrospection())
	app.Entity("contracts", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	app.MCP.UnregisterTool("contracts_list")
	must(t, app.MCP.RegisterTool("contracts_list", "explicit replacement", nil, answerWith(nil, nil)))
	wantErrContains(t, app.InitPlugins(), "already registered")
}

func TestDevInspectToolsNeedTheLoopsKey(t *testing.T) {
	a := devApp(t, func(a *App) { a.SetDevPeople(fakePeople{}) })
	keyed := []string{devstate.OutputTool, "dev_request", "dev_requests", "dev_db_schema", "dev_db_query", "dev_users", "dev_user_create", devstate.SessionTool}
	checkTruef(t, containsAll(listDev(t, a, a.devInspect.key), keyed), "with key missing %v", keyed)
	for _, key := range []string{"", "wrong", a.devInspect.key + "x"} {
		open := listDev(t, a, key)
		for _, name := range keyed {
			checkFalsef(t, slices.Contains(open, name), "key %q lists %s", key, name)
			var out devAnswer
			err := askMCP(t, a, key, "tools/call", map[string]any{"name": name, "arguments": map[string]any{"path": "/", "sql": "SELECT 1", "as": "a", "email": "a"}}, &out)
			checkFalsef(t, err == nil || !strings.Contains(err.Message, "not found"), "key %q calls %s: %+v, %v", key, name, out, err)
		}
		checkTruef(t, containsAll(open, []string{devstate.StatusTool, "app_pages", "app_entities", "app_find_route"}), "key %q missing shape tools: %v", key, open)
	}
	a.guardDevMCPBind("0.0.0.0:8080", "tcp")
	for _, name := range append(keyed, "app_pages") {
		checkFalsef(t, a.MCP.HasTool(name), "%s stays on an exposed address", name)
	}
}

func TestDevInspectorNeedsTheDevLoop(t *testing.T) {
	record := newDevRecorder(t)
	t.Setenv("GOFASTR_ENV", "development")
	for _, tc := range []struct{ name, dev, optOut, dir string }{{"not in dev", "", "", record.Dir()}, {"opted out", "1", "0", record.Dir()}, {"no record", "1", "", ""}, {"no key", "1", "", t.TempDir()}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFASTR_DEV", tc.dev)
			t.Setenv("GOFASTR_DEV_MCP", tc.optOut)
			t.Setenv(devstate.DirEnv, tc.dir)
			a := NewApp()
			a.SetDevPeople(fakePeople{})
			checkTrue(t, a.devInspect == nil, "the app records its requests")
		})
	}
}

func explode() { panic("kaput") }

type devRequestFacts struct {
	Status    any
	Route     string
	SQL       []devStatement
	SQLTotal  int `json:"sql_total"`
	Headers   map[string]string
	Panic     string
	RequestID string `json:"request_id"`
	Reached   map[string]any
}

func explainedApp(t *testing.T) *App {
	return devApp(t, func(a *App) {
		a.Router().Get("/n1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for i := range 3 {
				var body string
				wantNoErr(t, a.DB.QueryRowContext(r.Context(), "SELECT body FROM notes WHERE id = ?", i%2+1).Scan(&body))
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "s3cret"})
			_, _ = w.Write([]byte(r.Host + r.Header.Get("X-Test") + r.URL.Query().Get("q")))
		}))
		a.Router().Post("/echo", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			_, _ = w.Write([]byte(r.Header.Get("Content-Type") + " " + r.PostForm.Get("a")))
		}))
		a.Router().Get("/big", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("x", devBodyMax+1000)))
		}))
		a.Router().Get("/long", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			for _, tail := range []string{"1", "2"} {
				wantNoErr(t, err2(a.DB.ExecContext(r.Context(), "SELECT 1 /* "+strings.Repeat("x", devStatementText)+" */ + "+tail)))
			}
		}))
		a.Router().Get("/panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { explode() }))
	})
}

func TestDevRequestExplainsTheResponse(t *testing.T) {
	a := explainedApp(t)
	var got devRequestFacts
	out := callDev(t, a, "dev_request", map[string]any{"path": "/n1?q=z&token=abc", "headers": map[string]any{"X-Test": "h"}}, &got)
	checkFalsef(t, got.Status != 200.0 || got.Route != "GET /n1" || got.SQLTotal != 3 || len(got.SQL) != 1 || got.SQL[0].Count != 3, "facts = %+v", got)
	checkEq(t, out.text(), "body:\nlocalhost:8080hz")
	checkTruef(t, strings.HasPrefix(got.Headers["Set-Cookie"], "sid=hidden"), "cookie = %q", got.Headers["Set-Cookie"])
	var kept devRequest
	callDev(t, a, "dev_requests", map[string]any{"id": got.RequestID}, &kept)
	checkFalsef(t, kept.Path != "/n1?q=z&token=hidden" || len(kept.SQL) != 1, "kept = %+v", kept)
	checkEq(t, callDev(t, a, "dev_request", map[string]any{"path": "/echo", "form": map[string]any{"a": "b"}}, nil).text(), "body:\napplication/x-www-form-urlencoded b")
}

func TestDevRequestExplainsAFailure(t *testing.T) {
	a := explainedApp(t)
	var got devRequestFacts
	out := callDev(t, a, "dev_request", map[string]any{"path": "/panic"}, &got)
	checkAnyEq(t, got.Status, 500.0)
	checkEq(t, got.Panic, "kaput")
	checkContains(t, out.text(), "framework.explode")
	got = devRequestFacts{}
	callDev(t, a, "dev_request", map[string]any{"path": "/echo", "method": "GET"}, &got)
	checkFalsef(t, got.Status != 405.0 || got.Reached["matched"] != "nothing", "wrong method = %+v", got)
	var list struct{ Requests []devRequest }
	callDev(t, a, "dev_requests", map[string]any{"min_status": 500}, &list)
	checkFalsef(t, len(list.Requests) != 1 || list.Requests[0].Path != "/panic" || list.Requests[0].Stack != "", "failures = %+v", list.Requests)
	for _, args := range []map[string]any{{"path": "http://elsewhere/"}, {"path": "//elsewhere"}, {"path": "/", "json": 1, "body": "x"}, {"path": "/", "as": "someone"}} {
		checkDevErr(t, a, "dev_request", args)
	}
}

func TestDevRequestKeepsLongStatementsApart(t *testing.T) {
	var got devRequestFacts
	callDev(t, explainedApp(t), "dev_request", map[string]any{"path": "/long"}, &got)
	checkFalsef(t, len(got.SQL) != 2 || got.SQL[0].Query != got.SQL[1].Query || len(got.SQL[0].Query) > devStatementText, "SQL = %+v", got.SQL)
}

func TestDevRequestLogHoldsWhatTheClientGot(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	a := devApp(t, func(a *App) {
		a.Router().Get("/slow", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	w := serveReq(t, a.Router(), http.MethodGet, "/slow", nil, withReqCtx(ctx))
	seen, ok := a.devInspect.requests.byID(w.Header().Get("X-Request-ID"))
	checkFalsef(t, !ok || w.Code < http.StatusInternalServerError || seen.Status != w.Code || seen.Route != "GET /slow", "client %d vs log %+v, %v", w.Code, seen, ok)
}

func TestDevToolsBoundWhatAClientAsksFor(t *testing.T) {
	for _, tc := range []struct {
		n    float64
		want int
	}{{-3, 1}, {0, 1}, {1, 1}, {7, 7}, {500, 500}, {501, 500}, {1e300, 500}} {
		checkEq(t, within(tc.n, 1, 500), tc.want)
	}
	a := explainedApp(t)
	var got struct {
		Rows     [][]any
		More     bool
		Requests []devRequest
	}
	callDev(t, a, "dev_db_query", map[string]any{"sql": "SELECT id FROM notes", "limit": -1}, &got)
	checkFalsef(t, len(got.Rows) != 1 || !got.More, "rows for limit -1 = %+v", got)
	for _, most := range []int{-1, 0} {
		checkNotContains(t, callDev(t, a, "dev_request", map[string]any{"path": "/n1?q=body", "max_body": most}, nil).text(), "body:")
	}
	out := callDev(t, a, "dev_request", map[string]any{"path": "/big", "max_body": 1e9}, nil).text()
	checkFalsef(t, len(out) < devBodyMax || len(out) > devBodyMax+100, "max_body 1e9 answered %d bytes", len(out))
	callDev(t, a, "dev_requests", map[string]any{"limit": -1}, &got)
	checkEq(t, len(got.Requests), 1)
}

func TestDevRequestLogIsBounded(t *testing.T) {
	var log devRequestLog
	for i := range devKeptRequests + 5 {
		log.add(devRequest{ID: string(rune('a' + i))})
	}
	checkEq(t, len(log.kept), devKeptRequests)
	checkEq(t, log.kept[0].ID, string(rune('a'+5)))
	var sqlLog devSQL
	for i := range devKeptStatements + 3 {
		sqlLog.add(tracing.Statement{Query: strings.Repeat("x", i+1)})
	}
	list, total, unlisted := sqlLog.read()
	checkEq(t, len(list), devKeptStatements)
	checkEq(t, total, devKeptStatements+3)
	checkEq(t, unlisted, 3)
}

func TestDevDBQueryOnlyReads(t *testing.T) {
	a := devApp(t, nil)
	var got struct {
		Columns []string
		Rows    [][]any
		More    bool
	}
	callDev(t, a, "dev_db_query", map[string]any{"sql": "SELECT id, body, api_token FROM notes WHERE id > ? ORDER BY id", "args": []any{0}, "limit": 1}, &got)
	checkFalsef(t, len(got.Rows) != 1 || got.Rows[0][1] != "one" || got.Rows[0][2] != "hidden" || !got.More, "rows = %+v", got)
	for _, q := range []string{"DELETE FROM notes", "WITH x AS (SELECT 1) DELETE FROM notes", "SELECT 1; DELETE FROM notes", "SELECT 1; PRAGMA query_only=0; DELETE FROM notes", "COMMIT", "PRAGMA writable_schema=1", ""} {
		checkDevErr(t, a, "dev_db_query", map[string]any{"sql": q})
	}
	checkEq(t, queryInt(t, a.DB, "SELECT COUNT(*) FROM notes"), 2)
	wantNoErrf(t, err2(a.DB.Exec("INSERT INTO notes VALUES (3, 'three', '')")), "app cannot write after read")
	var sch struct {
		Dialect string
		Tables  []devTable
	}
	callDev(t, a, "dev_db_schema", map[string]any{"table": "NOTES"}, &sch)
	checkFalsef(t, len(sch.Tables) != 1 || !strings.Contains(sch.Tables[0].Definition, "api_token"), "schema = %+v", sch)
}

// The engine must stop a write by itself, so devQuery is handed what oneReadStatement would refuse.
func TestDevQueryLeavesTheEngineNoWrite(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)`, `INSERT INTO notes VALUES (1, 'one')`)
		a := NewApp(WithDB(db))
		for _, text := range []string{"DELETE FROM notes", "SELECT 1; COMMIT; DELETE FROM notes", "COMMIT; DELETE FROM notes"} {
			_, _ = a.devQuery(t.Context(), text, nil, 5)
			wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM notes"), 1, text)
		}
		execSQL(t, db, `INSERT INTO notes VALUES (2, 'two')`)
	})
}

// A sequence keeps its new value through a rollback, so only the read-only transaction stops this one.
func TestDevQueryMovesNoSequence(t *testing.T) {
	forEachPG(t, "SQLite has no sequences", func(t *testing.T, db *sql.DB) {
		execSQL(t, db, `CREATE SEQUENCE ticket`)
		a := NewApp(WithDB(db))
		for _, text := range []string{"SELECT setval('ticket', 99)", "SELECT nextval('ticket')"} {
			checkErrf(t, err2(a.devQuery(t.Context(), text, nil, 5)), "SECURITY: [dev-query-writes] %s ran", text)
		}
		var last int
		var called bool
		must(t, db.QueryRow("SELECT last_value, is_called FROM ticket").Scan(&last, &called))
		checkEq(t, last, 1)
		checkFalse(t, called, "sequence called")
	})
}

func TestDevQueryLeavesTheAppsSessionsAlone(t *testing.T) {
	forEachPG(t, "only a Postgres read can change its session", func(t *testing.T, db *sql.DB) {
		db.SetMaxOpenConns(1)
		execSQL(t, db, `CREATE TABLE notes (id INTEGER PRIMARY KEY)`)
		a := NewApp(WithDB(db))
		for _, text := range []string{"SELECT set_config('search_path', 'nowhere', false)", "SELECT pg_advisory_lock(7)"} {
			mustf(t, err2(a.devQuery(t.Context(), text, nil, 5)), "%s", text)
		}
		execSQL(t, db, `INSERT INTO notes VALUES (1)`)
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid()`), 0, "advisory locks")
	})
}

func TestDevQueryStopsAtItsBudget(t *testing.T) {
	old := devQueryBudget
	devQueryBudget = 200 * time.Millisecond
	t.Cleanup(func() { devQueryBudget = old })
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		checkErrIs(t, err2(NewApp(WithDB(db)).devQuery(ctx, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT COUNT(*) FROM n", nil, 5)), context.DeadlineExceeded)
		checkTrue(t, ctx.Err() == nil, "caller context canceled")
	})
}

// The panic that a rollback beside the read can cause needs a gap too short to hit here, so this looks for the rollback.
func TestDevReadEndsOnlyWhenItReturns(t *testing.T) {
	forEachPG(t, "only the Postgres read retires its connection", func(t *testing.T, db *sql.DB) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		err := NewApp(WithDB(db)).inDevReadTx(ctx, func(_ context.Context, tx devReadTx) error {
			cancel()
			time.Sleep(100 * time.Millisecond)
			stmt, err := tx.PrepareContext(t.Context(), "SELECT 1")
			if err != nil {
				return err
			}
			return stmt.Close()
		})
		wantNoErrf(t, err, "the read ended beside its function")
	})
}

func TestDevQueryIsLimitedByTheServerToo(t *testing.T) {
	forEachPG(t, "SQLite runs in the app and has no request to lose", func(t *testing.T, db *sql.DB) {
		db.SetMaxOpenConns(1)
		a := NewApp(WithDB(db))
		limit := func() int64 {
			return mustVal(a.devQuery(t.Context(), "SELECT setting::bigint FROM pg_settings WHERE name = 'statement_timeout'", nil, 5))(t)["rows"].([][]any)[0][0].(int64)
		}
		ms, most := limit(), (devQueryBudget + time.Second).Milliseconds()
		checkFalsef(t, ms < 1000 || ms > most, "statement_timeout = %d ms, want 1000..%d", ms, most)
		execSQL(t, db, `SET statement_timeout = 500`)
		checkEq(t, limit(), int64(500))
	})
}

func TestDevQueryStopsAtItsLimit(t *testing.T) {
	old := devQueryBudget
	devQueryBudget = 5 * time.Second
	t.Cleanup(func() { devQueryBudget = old })
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		start := time.Now()
		got, err := NewApp(WithDB(db)).devQuery(t.Context(), "WITH RECURSIVE endless(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM endless) SELECT i FROM endless", nil, 3)
		checkFalsef(t, time.Since(start) >= devQueryBudget, "three rows took %v", time.Since(start))
		wantNoErr(t, err)
		checkEq(t, fmt.Sprint(got["rows"], got["more"]), "[[1] [2] [3]] true")
	})
}

func TestDevDBToolsReadBothEngines(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)`, `INSERT INTO notes VALUES (1, 'one')`)
		a := NewApp(WithDB(db))
		got := mustVal(a.devQuery(t.Context(), "SELECT body FROM notes WHERE id = $1", []any{1}, 5))(t)
		rows, ok := got["rows"].([][]any)
		checkTruef(t, ok && len(rows) == 1 && rows[0][0] == "one", "rows = %v", got)
		checkContains(t, fmt.Sprint(mustVal(a.toolDevDBSchema(t.Context(), map[string]any{"table": "notes"}))(t)), "body")
	})
}

func TestOneReadStatement(t *testing.T) {
	for _, tc := range []struct {
		sql                string
		sqlite, onPostgres bool
	}{
		{"select 1", true, true},
		{" -- why\n /* x */ (SELECT 1);  -- done\n", true, true},
		{"SELECT ';', \"a;b\" FROM t", true, true},
		{"SELECT 1; COMMIT", false, false},
		{"SELECT '\\'; COMMIT; --'", false, false},
		{"SELECT E'\\'; COMMIT; --'", false, true},
		{"SELECT '\\'; COMMIT", false, false},
		{"SELECT 'a' LIKE'a\\'; COMMIT; --'", false, false},
		{"SELECT 1 AS a$x$; COMMIT; SELECT 1 AS b$x$", false, false},
		{"SELECT $$;$$", false, true},
		{"SELECT $a$ $$ $a$; COMMIT", false, false},
		{"SELECT 1 /* /* */ ; COMMIT --*/", false, true},
		{"SELECT `a;b`", true, false},
		{"SELECT [a;b]", true, false},
		{"UPDATE t SET a = 1", false, false},
		{"'x'; SELECT 1", false, false},
		{"", false, false},
		{"SELECT 1 -- ; COMMIT", true, true},
		{"SELECT [a;b", true, false},
		{"SELECT $x$ ; COMMIT", false, true},
		{"1; SELECT 1", false, false},
		{") SELECT 1", false, false},
	} {
		checkEq(t, oneReadStatement(tc.sql, false) == nil, tc.sqlite, "sqlite "+tc.sql)
		checkEq(t, oneReadStatement(tc.sql, true) == nil, tc.onPostgres, "postgres "+tc.sql)
	}
}

type sourcedHandler struct{}

func (sourcedHandler) ServeHTTP(http.ResponseWriter, *http.Request) {}

func TestDevToolsShowBinaryAsSizeAndNameWhereCodeLives(t *testing.T) {
	a := devApp(t, func(a *App) {
		a.Router().Post("/mirror", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sent, _ := io.ReadAll(r.Body)
			_, _ = w.Write(append([]byte(r.Method+" "+r.Header.Get("Content-Type")+" "), sent...))
		}))
		a.Router().Get("/bin", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte{0xff, 0xfe, 0x00}) }))
	})
	checkEq(t, callDev(t, a, "dev_request", map[string]any{"path": "/mirror", "json": map[string]any{"a": []any{1, "b"}}}, nil).text(), "body:\nPOST application/json {\"a\":[1,\"b\"]}")
	var got struct {
		BodyBytes int `json:"body_bytes"`
	}
	checkEq(t, callDev(t, a, "dev_request", map[string]any{"path": "/bin"}, &got).text(), "body:\n(not text)")
	checkEq(t, got.BodyBytes, 3)
	rows := mustVal(a.devQuery(t.Context(), "SELECT NULL AS gone, x'fffe' AS raw, x'6f6b' AS body, 'tok' AS api_token", nil, 5))(t)["rows"]
	checkEq(t, fmt.Sprint(rows), "[[<nil> (2 bytes) ok hidden]]")

	name, source := handlerSource(sourcedHandler{})
	checkEq(t, name, "framework.sourcedHandler")
	checkTruef(t, strings.HasPrefix(source, "mcp_dev_test.go:"), "a struct handler's source = %q", source)
	name, source = handlerSource(http.HandlerFunc(http.NotFound))
	checkTruef(t, name == "net/http.NotFound" && strings.Contains(source, "server.go:"), "a function handler is %q at %q", name, source)
	checkEq(t, methodSource(sourcedHandler{}, "Close", "String"), "")

	disk := errors.New("disk gone")
	for stage, want := range map[string]string{
		contractsrun.PipelineLoadConfig: "load contracts config: disk gone", contractsrun.PipelineScan: "scan /srv/app: disk gone",
		contractsrun.PipelineReadBaseline: "read baseline: disk gone", contractsrun.PipelineRun: "disk gone",
	} {
		err := pipelineErrWithStage("/srv/app", &contractsrun.PipelineError{Stage: stage, Err: disk})
		checkTruef(t, err.Error() == want && errors.Is(err, disk), "%s: %v", stage, err)
	}
	wantErrIs(t, pipelineErrWithStage("/srv/app", disk), disk)
}

func TestDevSchemaListsNoTriggerAsAnIndex(t *testing.T) {
	a := devApp(t, nil)
	execSQL(t, a.DB, `CREATE INDEX notes_body ON notes (body); CREATE TRIGGER notes_watch AFTER INSERT ON notes BEGIN SELECT 1; END`)
	var got struct{ Tables []devTable }
	callDev(t, a, "dev_db_schema", map[string]any{"table": "notes"}, &got)
	checkFalsef(t, len(got.Tables) != 1 || len(got.Tables[0].Indexes) != 1 || !strings.HasPrefix(got.Tables[0].Indexes[0], "CREATE INDEX"), "schema = %+v", got)
}

func TestShapeToolsDescribeTheApp(t *testing.T) {
	a := devApp(t, func(a *App) {
		a.Entity("posts", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Exposure: &entity.ExposureConfig{Public: true}})
		a.Router().Get("/found/{id}", http.HandlerFunc(foundHandler))
	})
	var list struct{ Entities []map[string]any }
	callDev(t, a, "app_entities", nil, &list)
	checkFalsef(t, len(list.Entities) != 1 || list.Entities[0]["name"] != "posts", "entities = %+v", list)
	var one struct {
		Fields []map[string]any
		Scope  map[string]any
	}
	callDev(t, a, "app_entities", map[string]any{"name": "Posts"}, &one)
	title := slices.IndexFunc(one.Fields, func(f map[string]any) bool { return f["name"] == "title" })
	checkFalsef(t, title < 0 || one.Fields[title]["type"] != "string" || one.Fields[title]["required"] != true || one.Scope["OwnerField"] != "user_id", "posts = %+v", one)
	var route map[string]string
	callDev(t, a, "app_find_route", map[string]any{"path": "/found/4"}, &route)
	checkFalsef(t, route["pattern"] != "/found/{id}" || !strings.HasSuffix(route["handler"], "foundHandler") || !strings.HasPrefix(route["source"], "mcp_dev_test.go:"), "route = %v", route)
}

func foundHandler(http.ResponseWriter, *http.Request) {}

func TestDevCronRunsAJobNow(t *testing.T) {
	ran := 0
	a := devApp(t, func(a *App) {
		s := cron.NewScheduler()
		must(t, s.Register(cron.CronJob{Name: "nightly", Spec: "0 3 * * *", Run: func(context.Context) error { ran++; return errors.New("no disk") }}))
		a.AddCron(s)
	})
	var list struct{ Jobs []map[string]string }
	callDev(t, a, "dev_cron", nil, &list)
	checkFalsef(t, len(list.Jobs) != 1 || list.Jobs[0]["name"] != "nightly" || list.Jobs[0]["next"] == "", "jobs = %+v", list)
	var done map[string]any
	callDev(t, a, "dev_cron", map[string]any{"run": "nightly"}, &done)
	checkFalsef(t, ran != 1 || done["ok"] != false || done["error"] != "no disk", "ran %d: %v", ran, done)
	checkDevErr(t, a, "dev_cron", map[string]any{"run": "nope"})
}

func TestDevPeopleTools(t *testing.T) {
	a := devApp(t, func(a *App) {
		a.SetDevPeople(fakePeople{})
		a.Router().Get("/me", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.Header.Get("Cookie"))) }))
	})
	var list struct {
		Users []DevUser
		Total int
	}
	callDev(t, a, "dev_users", map[string]any{"limit": 7}, &list)
	checkFalsef(t, len(list.Users) != 1 || list.Users[0].Email != "ada@example.com" || list.Total != 7, "users = %+v", list)
	var made DevUser
	callDev(t, a, "dev_user_create", map[string]any{"email": "bob@example.com", "roles": []any{"admin", "staff"}}, &made)
	checkFalsef(t, made.Email != "bob@example.com" || !slices.Equal(made.Roles, []string{"admin", "staff"}), "made = %+v", made)
	for want, args := range map[string]map[string]any{`"roles":[]`: {"email": "none@example.com", "roles": []any{}}, `"roles":null`: {"email": "default@example.com"}} {
		checkContains(t, callDevText(t, a, "dev_user_create", args), want)
	}
	checkDevErr(t, a, "dev_user_create", map[string]any{"email": "c@example.com", "roles": []any{1}})
	var session devstate.Session
	callDev(t, a, devstate.SessionTool, map[string]any{"as": "1"}, &session)
	checkFalsef(t, session.Name != "s" || session.Value != "v", "session = %+v", session)
	checkEq(t, callDev(t, a, "dev_request", map[string]any{"path": "/me", "as": "1"}, nil).text(), "body:\ns=v")
}

type aboutScreen struct{}

func (aboutScreen) Render() render.HTML                { return "<h1>About</h1>" }
func (aboutScreen) ScreenTitle(context.Context) string { return "About us" }

func TestPageToolsNameTheScreen(t *testing.T) {
	a := devApp(t, func(a *App) {
		site := uiapp.NewApp("site")
		site.Register("/about", aboutScreen{}, nil)
		site.Redirect("/old", "/about")
		a.Mount(uihost.New(site))
		a.Router().Post("/about", http.HandlerFunc(foundHandler))
		a.Router().Get("/files/", http.HandlerFunc(foundHandler))
	})
	var list struct{ Pages []map[string]any }
	callDev(t, a, "app_pages", nil, &list)
	old := slices.IndexFunc(list.Pages, func(p map[string]any) bool { return p["path"] == "/old" })
	checkFalsef(t, len(list.Pages) != 2 || old < 0 || list.Pages[old]["redirect_to"] != "/about", "pages = %+v", list.Pages)
	callDev(t, a, "app_pages", map[string]any{"contains": "ABOUT US"}, &list)
	checkFalsef(t, len(list.Pages) != 1 || list.Pages[0]["type"] != "framework.aboutScreen", "filtered = %+v", list.Pages)
	var found map[string]any
	callDev(t, a, "app_find_route", map[string]any{"path": "/about"}, &found)
	source, ok := found["source"].(string)
	checkTruef(t, ok && found["matched"] == "page" && strings.HasPrefix(source, "mcp_dev_test.go:"), "found = %+v", found)
	for _, tc := range []struct{ method, path, want string }{
		{"HEAD", "/about", `"matched":"page"`},
		{"POST", "/about", `"matched":"route"`},
		{"PUT", "/about", `"allowed":["GET","HEAD","POST"]`},
		{"GET", "/old", `"redirect_to":"/about"`},
		{"GET", "/files", `"redirect_to":"/files/"`},
		{"GET", "/nowhere", "no route or page"},
	} {
		checkContains(t, callDevText(t, a, "app_find_route", map[string]any{"path": tc.path, "method": tc.method}), tc.want)
	}
	checkTruef(t, strings.HasPrefix(methodSource(&aboutScreen{}, "Render"), "mcp_dev_test.go:"), "methodSource = %q", methodSource(&aboutScreen{}, "Render"))
}

func TestEntityToolShowsEveryRule(t *testing.T) {
	low, high := 1.0, 9.0
	a := devApp(t, func(a *App) {
		a.Entity("authors", entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
		a.Entity("books", entity.EntityConfig{
			Fields:       []schema.Field{{Name: "title", Type: schema.String}, {Name: "state", Type: schema.Enum, Values: []string{"new", "old"}, Default: "new"}, {Name: "stars", Type: schema.Int, Min: &low, Max: &high}, {Name: "author_id", Type: schema.UUID}},
			Relations:    []entity.Relation{{Type: entity.RelManyToOne, Name: "author", Entity: "authors", ForeignKey: []string{"author_id"}}},
			Indices:      []entity.Index{{Columns: []string{"stars"}}},
			SearchFields: []string{"title"},
		})
	})
	var one map[string]any
	out := callDev(t, a, "app_entities", map[string]any{"name": "books"}, &one)
	for _, want := range []string{`"values":["new","old"]`, `"default":"new"`, `"min":1`, `"max":9`, `"relations":[{`, `"indexes":[{`, `"search_fields":["title"]`} {
		checkContains(t, out.Content[0].Text, want)
	}
	bad := callDev(t, a, "app_entities", map[string]any{"name": "films"}, nil)
	checkTrue(t, bad.IsError, "unknown entity")
	checkContains(t, bad.Content[0].Text, "authors, books")
}

func TestDevLoopToolsFollowTheRecord(t *testing.T) {
	record := newDevRecorder(t)
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
	for _, tc := range []struct {
		name, dev, optOut, dir, bind string
		want                         bool
	}{
		{"under gofastr dev", "1", "", record.Dir(), "localhost:8080", true},
		{"opted out", "1", "0", record.Dir(), "localhost:8080", false},
		{"exposed bind", "1", "", record.Dir(), "0.0.0.0:8080", false},
		{"no record", "1", "", "", "localhost:8080", false},
		{"not in dev", "", "", record.Dir(), "localhost:8080", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFASTR_DEV", tc.dev)
			t.Setenv("GOFASTR_DEV_MCP", tc.optOut)
			t.Setenv(devstate.DirEnv, tc.dir)
			a := mcpInitApp(t, WithMCPIntrospection())
			a.guardDevMCPBind(tc.bind, "tcp")
			checkEq(t, a.MCP.HasTool(devstate.StatusTool), tc.want, "dev_status")
			checkEq(t, a.MCP.HasTool(devstate.OutputTool), tc.want, "dev_output")
		})
	}
}

func TestDevStatusShowsNoOutputWithoutTheKey(t *testing.T) {
	record := newDevRecorder(t)
	a := devApp(t, func(*App) { t.Setenv(devstate.DirEnv, record.Dir()) })
	_, _ = io.WriteString(record.Tee(io.Discard), "panic: s3cret\n")
	record.Phase(devstate.Exited, "exit status 2")
	var out devAnswer
	if err := askMCP(t, a, "", "tools/call", map[string]any{"name": devstate.StatusTool, "arguments": map[string]any{}}, &out); err != nil {
		t.Fatal(err)
	}
	checkFalsef(t, len(out.Content) == 0 || !strings.Contains(out.Content[0].Text, devstate.Exited) || strings.Contains(out.Content[0].Text, "s3cret"), "SECURITY: [output-disclosure] dev_status = %+v", out)
}

func TestAppAddsItsOwnDevTools(t *testing.T) {
	a := devApp(t, func(a *App) {
		a.AddDevTool(DevTool{
			Name: "seed_notes", Description: "Fill the database.", Input: []schema.Field{{Name: "count", Type: schema.Int, Required: true, Min: new(1.0), Max: new(9.0)}, {Name: "note_kind", WireName: "kind", Type: schema.String, Pattern: "^[a-z]+$"}},
			Run: func(_ context.Context, args map[string]any) (any, error) {
				return map[string]any{"made": args["count"]}, nil
			},
		})
		a.AddDevTool(DevTool{Name: "app_routes", Description: "Ours.", ReadOnly: true, Run: answerWith("our routes", nil)})
		a.AddDevTool(DevTool{Name: "dev_db_query", Description: "Ours.", Run: answerWith(mcp.ToolResult{Content: []mcp.Content{mcp.TextContent("our rows")}}, nil)})
		a.AddDevTool(DevTool{Name: "fails", Description: "Fails.", Run: answerWith(nil, errors.New("no disk"))})
		a.AddDevTool(DevTool{Name: "odd", Description: "Answers what JSON cannot hold.", Run: answerWith(func() {}, nil)})
		a.AddDevTool(DevTool{Name: "panics", Description: "Panics.", Run: func(context.Context, map[string]any) (any, error) { explode(); return nil, nil }})
		a.AddDevTool(DevTool{Name: "quiet", Description: "Says nothing.", Run: answerWith(nil, nil)})
	})
	for _, tc := range []struct {
		tool, want string
		args       map[string]any
		isError    bool
	}{
		{"seed_notes", `{"made":3}`, map[string]any{"count": 3}, false},
		{"seed_notes", "count: ", map[string]any{"count": 10}, true},
		{"seed_notes", "kind: ", map[string]any{"count": 1, "kind": "A"}, true},
		{"seed_notes", `{"made":9}`, map[string]any{"count": 9, "kind": "a"}, false},
		{"app_routes", "our routes", nil, false},
		{"dev_db_query", "our rows", nil, false},
		{"fails", "no disk", nil, true},
		{"odd", "unsupported type", nil, true},
		{"panics", "panic: kaput\ngithub.com/DonaldMurillo/gofastr/framework.explode", nil, true},
		{"quiet", "done", nil, false},
	} {
		out := callDev(t, a, tc.tool, tc.args, nil)
		checkFalsef(t, out.IsError != tc.isError || !strings.Contains(out.Content[0].Text, tc.want), "%s = %+v, want %q", tc.tool, out, tc.want)
	}
	checkTrue(t, containsAll(listDev(t, a, a.devInspect.key), []string{"app_plugins", "app_unmounted", "dev_db_schema", "dev_requests"}), "replacing a tool lost others")
	var refused devAnswer
	if err := askMCP(t, a, a.devInspect.key, "tools/call", map[string]any{"name": "seed_notes", "arguments": map[string]any{"count": "three"}}, &refused); err == nil && !refused.IsError {
		t.Errorf("a wrong argument reached the tool: %+v", refused)
	}
	open := listDev(t, a, "")
	checkFalse(t, slices.Contains(open, "seed_notes") || slices.Contains(open, "app_routes"), "client without key sees app tools")
	a.guardDevMCPBind("0.0.0.0:8080", "tcp")
	checkFalse(t, a.MCP.HasTool("seed_notes"), "the app's tool stays on an exposed address")
}

func TestAddDevToolShowsWhatItPrinted(t *testing.T) {
	a := devApp(t, func(a *App) {
		a.AddDevTool(DevTool{Name: "chatty", Description: "Prints.", Run: func(context.Context, map[string]any) (any, error) {
			f, err := os.OpenFile(a.devInspect.dir+"/output.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				return nil, err
			}
			_, err = fmt.Fprintln(f, "made 3 notes")
			return "ok", errors.Join(err, f.Close())
		}})
	})
	out := callDev(t, a, "chatty", nil, nil)
	checkFalsef(t, len(out.Content) != 2 || out.Content[1].Text != "printed:\nmade 3 notes", "answer = %+v", out)
}

func TestAddDevToolRefusesAToolNobodyCouldCall(t *testing.T) {
	run := answerWith(nil, nil)
	a := devApp(t, func(a *App) { a.AddDevTool(DevTool{Name: "mine", Description: "d", Run: run}) })
	late := a.devInspect
	a.devInspect = &devInspector{added: late.added}
	for want, tool := range map[string]DevTool{
		"needs a Name":           {Description: "d", Run: run},
		"a Description":          {Name: "x", Run: run},
		"and a Run":              {Name: "x", Description: "d"},
		"answers that name":      {Name: "browser_open", Description: "d", Run: run},
		"already adds a tool of": {Name: "mine", Description: "d", Run: run},
	} {
		mustPanicContains(t, want, func() { a.AddDevTool(tool) })
	}
	a.devInspect = late
	mustPanicContains(t, "has started", func() { a.AddDevTool(DevTool{Name: "x", Description: "d", Run: run}) })
	a.devInspect = nil
	a.AddDevTool(DevTool{})
	checkTrue(t, a.DevPeople() == nil, "accounts outside gofastr dev")
}
