package primitives

import (
	"bufio"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var sentenceBreak = regexp.MustCompile(`[.!?]\s+\S`)

//gofastr:test-reads primitives/ *.go *.md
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
	lines := strings.Count(string(guide), "\n")
	if len(guide) > 0 && guide[len(guide)-1] != '\n' {
		lines++
	}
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

// ruleRef is the primitive/invariant pair that ends a numbered rule,
// whatever separates the rule from it. Paths earlier in the rule, such
// as `framework/ui`, are not references.
var ruleRef = regexp.MustCompile("(?m)^\\d+\\. .*?((?:`[a-z0-9.-]+/[a-z0-9-]+`(?:, )?)+)\\.?$")

var oneRef = regexp.MustCompile("`([a-z0-9.-]+)/([a-z0-9-]+)`")

func ruleRefs(guide string) [][2]string {
	var refs [][2]string
	for _, m := range ruleRef.FindAllStringSubmatch(guide, -1) {
		for _, r := range oneRef.FindAllStringSubmatch(m[1], -1) {
			refs = append(refs, [2]string{r[1], r[2]})
		}
	}
	return refs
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
	root := filepath.Join("..", "..")
	for _, tree := range sweptTrees {
		checked := 0
		err := filepath.WalkDir(filepath.Join(root, tree), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := d.Name()
			if d.IsDir() {
				if name == "testdata" || name == "node_modules" || (path != filepath.Join(root, tree) && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_"))) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			checked++
			if rel = filepath.ToSlash(rel); len(c.Chain(rel)) == 0 {
				t.Errorf("%s has no owner: add it to the code list of the primitive whose job it does, or add a primitive", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if checked == 0 {
			t.Errorf("%s holds no Go file: the check would pass on an empty tree", tree)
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
	if len(c.NorthStars) == 0 {
		t.Fatal("the repo registry holds no north star under primitives/northstars/")
	}
	for _, p := range c.Primitives {
		if len(c.NorthStarsOf(p.ID)) == 0 {
			t.Errorf("%s is covered by no north star under %s: add it (or its top-level ancestor) to a north star's covers list", p.ID, NorthStarsDir)
		}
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
	for _, p := range c.Primitives {
		for _, twin := range p.Twins {
			if !twin.Apart() {
				t.Errorf("%s: twins entry %q waits to be merged: make its sites one implementation that every site calls, or, only where the code cannot be shared, mark it status: apart with a why and parity tests", p.ID, twin.Job)
			}
		}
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

var (
	genGoHeader = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$|^//gofastr:generated`)
	goDirective = regexp.MustCompile(`^//(go:|gofastr:|nolint|line |export )|// ?\+build`)
)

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
		codeC, codeT, testC, testT := countGoComments(t, filepath.Join(root, c.dir))
		checkCommentBps(t, c.dir, "code", codeC, codeT, c.codeBps)
		checkCommentBps(t, c.dir, "tests", testC, testT, c.testBps)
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

func countGoComments(t *testing.T, dir string) (codeC, codeT, testC, testT int) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipCommentDir(d.Name(), path != dir) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		c, n, gen := scanGoFileComments(t, path)
		if gen {
			return nil
		}
		if strings.HasSuffix(d.Name(), "_test.go") {
			testC += c
			testT += n
		} else {
			codeC += c
			codeT += n
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return codeC, codeT, testC, testT
}

func skipCommentDir(name string, nested bool) bool {
	if name == "testdata" || name == "vendor" || name == "node_modules" {
		return true
	}
	return nested && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "dist")
}

func scanGoFileComments(t *testing.T, path string) (comments, total int, generated bool) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimLeft(sc.Text(), " \t")
		if line == "" {
			continue
		}
		if genGoHeader.MatchString(line) {
			return 0, 0, true
		}
		total++
		if strings.HasPrefix(line, "//") && !goDirective.MatchString(line) {
			comments++
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return comments, total, false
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
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if skipDocDir(rel, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		total++
		if strings.HasPrefix(rel, "docs/") {
			docsCount++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total, docsCount
}

func skipDocDir(rel, name string) bool {
	if rel == "." {
		return false
	}
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	switch name {
	case "testdata", "vendor", "node_modules", "dist":
		return true
	}
	return rel == "evals" || rel == "framework/docs/content" || rel == "examples/site"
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
