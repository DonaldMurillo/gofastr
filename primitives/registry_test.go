package primitives_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/primitives"
)

func TestFindRootCheckoutBoundary(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(root, "nested")
	for _, dir := range []string{filepath.Join(root, "primitives"), child} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.org/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(child)
	if got, err := primitives.FindRoot(); err != nil || got != root {
		t.Fatalf("parent registry = %q, %v", got, err)
	}
	if err := os.WriteFile("go.mod", []byte("module example.org/sub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("primitives", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("primitives/types.go", []byte("package primitives\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := primitives.FindRoot(); err != nil || got != root {
		t.Errorf("a nested Go package hid the parent registry: %q, %v", got, err)
	}
	if err := os.WriteFile(".git", []byte("gitdir: elsewhere\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := primitives.FindRoot(); !errors.Is(err, primitives.ErrNoRegistry) {
		t.Fatalf("crossed checkout boundary: %v", err)
	}
}

func TestProductionCommentEnforcers(t *testing.T) {
	for _, kind := range []string{primitives.KindMaxGoCommentLines, primitives.KindMaxGoInternalCommentLines, primitives.KindMaxGoDocCommentLines,
		primitives.KindMaxSourceCommentLines, primitives.KindMaxSourceTestCommentLines} {
		if !slices.Contains(primitives.EnforcerKinds(), kind) || (primitives.Enforcer{Kind: kind}).Tier() != primitives.TierFormal {
			t.Errorf("missing formal enforcer %q", kind)
		}
	}
}

func consumerProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, data := range map[string]string{
		"go.mod":     "module example.org/plain\n",
		"api/api.go": "package api\n",
		"db/db.go":   "package db\n",
		"AGENTS.md":  "1. Follow `api/returns-errors`.\n",
		"primitives/api/primitive.yml": `primitive: api
summary: Public operations.
code: [api/]
imports:
  - deny: db
    from: [api]
    why: No direct database access.
    instead: Pass a value.
invariants:
  - id: returns-errors
    rule: Operations return errors.
    judge: Does an operation swallow an error?
`,
		"primitives/northstars/design.yml": `northstar: design
summary: Keep dependencies explicit.
when: [changing operations]
covers: [api]
decisions:
  - id: separate
    date: 2026-12-20
    status: accepted
    decision: Keep storage separate.
    rejected:
      - option: Combine packages.
        why: Couples clients to storage.
    upholds: [api/returns-errors]
`,
	} {
		filename := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestConsumerRegistry(t *testing.T) {
	reg, parse, err := primitives.Load(consumerProject(t))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if got := reg.ToolCommand(); got != "gofastr primitives" {
		t.Errorf("external command hint = %q", got)
	}
	if !reg.Strict() {
		t.Error("an external project without config must use strict checks")
	}
	if problems := append(parse, reg.Lint()...); len(problems) != 0 {
		t.Fatalf("registry problems: %v", problems)
	}
	var owners []*primitives.Primitive = reg.Chain("api/api.go")
	var stars []*primitives.NorthStar = reg.NorthStarsForFile("api/api.go")
	if len(owners) != 1 || owners[0].ID != "api" || len(stars) != 1 || stars[0].ID != "design" {
		t.Fatalf("owners %v, stars %v", owners, stars)
	}
	if inv := reg.Invariant(owners[0], "returns-errors"); inv == nil || inv.Tier() != primitives.TierJudged {
		t.Fatalf("missing rule: %v", inv)
	}
	files, err := reg.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if src := string(files["api/"+primitives.ImportsTestFile]); !strings.Contains(src, `"github.com/DonaldMurillo/gofastr/cmd/primitives/importcheck"`) || !strings.Contains(src, `"example.org/plain/db"`) {
		t.Errorf("generated import test requires a private copy or uses the wrong module:\n%s", src)
	}
}

func TestPublicIntentGraphConstants(t *testing.T) {
	reg, parse, err := primitives.Load(consumerProject(t))
	if err != nil || len(parse) != 0 {
		t.Fatalf("Load: err=%v parse=%v", err, parse)
	}
	defer reg.Close()

	blocked := reg.PlanWork("Import db inside api/api.go", nil)
	if blocked.Status != primitives.StatusBlocked {
		t.Fatalf("blocked status = %q, want %q", blocked.Status, primitives.StatusBlocked)
	}
	if blocked.Graph == nil || blocked.Graph.Version != primitives.GraphVersion {
		t.Fatalf("graph version = %+v, want %q", blocked.Graph, primitives.GraphVersion)
	}
	settled := reg.PlanWork("Why does api not import db? Read-only question, change no file.", nil)
	if settled.Status != primitives.StatusSettled {
		t.Fatalf("read-only import question status = %q, want %q", settled.Status, primitives.StatusSettled)
	}
	kinds := []primitives.NodeKind{
		primitives.NodeTask, primitives.NodePath, primitives.NodeSymbol,
		primitives.NodePrimitive, primitives.NodeNorthStar, primitives.NodeRule,
		primitives.NodeDecision, primitives.NodeObligation, primitives.NodeTwin,
		primitives.NodeConflict, primitives.NodeGap,
	}
	statuses := []primitives.NodeStatus{
		primitives.StatusSettled, primitives.StatusBlocked, primitives.StatusGuarded,
		primitives.StatusNeedsInfo, primitives.StatusAmbiguous, primitives.StatusSubjective,
	}
	edges := []primitives.EdgeKind{
		primitives.EdgeContains, primitives.EdgeOwns, primitives.EdgeAppliesTo,
		primitives.EdgeDecidedBy, primitives.EdgeBlocks, primitives.EdgeGuards,
		primitives.EdgeFlowsTo, primitives.EdgeSiblingSymbol, primitives.EdgeParityWith,
	}
	if slices.Contains(kinds, "") || slices.Contains(statuses, "") || slices.Contains(edges, "") {
		t.Fatalf("empty graph constant exported: kinds=%v statuses=%v edges=%v", kinds, statuses, edges)
	}
}
