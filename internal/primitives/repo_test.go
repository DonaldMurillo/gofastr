package primitives

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

var sentenceBreak = regexp.MustCompile(`[.!?]\s+\S`)

//gofastr:test-reads **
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

//gofastr:test-reads /AGENTS.md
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

//gofastr:test-reads /CLAUDE.md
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

//gofastr:test-reads /AGENTS.md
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

//gofastr:test-reads primitives/ *.go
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
//
//gofastr:test-reads primitives/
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
//
//gofastr:test-reads primitives/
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
//
//gofastr:test-reads primitives/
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
//
//gofastr:test-reads primitives/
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

//gofastr:test-reads *.go
func TestCommentRatioStaysUnderCeiling(t *testing.T) {
	root := filepath.Join("..", "..")
	ceilings := []commentCeiling{
		{dir: ".", codeBps: 530, testBps: 1134},
		{dir: "core", codeBps: 611, testBps: 1125},
		{dir: "core-ui", codeBps: 533, testBps: 1433},
		{dir: "framework", codeBps: 579, testBps: 1137},
		{dir: "battery", codeBps: 542, testBps: 1045},
		{dir: "cmd", codeBps: 272, testBps: 984},
		{dir: "internal", codeBps: 385, testBps: 947},
		{dir: "kiln", codeBps: 265, testBps: 1295},
		{dir: "examples", codeBps: 950, testBps: 1322},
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

const (
	nonWebsiteMarkdownCeiling = 81
	docsDirMarkdownCeiling    = 8
)

//gofastr:test-reads *.md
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
	files, err := markdownFiles(os.DirFS(root), "evals", "framework/docs/content", "examples/site")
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

//gofastr:test-reads primitives/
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
