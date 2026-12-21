package primitives

import (
	"strings"
	"testing"
)

func TestAssuranceTiersAndFuzzProperty(t *testing.T) {
	root := t.TempDir()
	write(t, root, "AGENTS.md", "1. See `scope/inv-example`.\n")
	write(t, root, "go.mod", "module example.com/test\n")
	write(t, root, "pkg/scope/scope.go", "package scope\n")
	write(t, root, "pkg/scope/scope_test.go", `package scope
import "testing"
func TestExample(t *testing.T) {}
func TestExhaustiveGate(t *testing.T) {}
func TestModelLifecycle(t *testing.T) {}
func FuzzReadScope(f *testing.F) {}
`)
	write(t, root, "primitives/northstars/security.yml", `northstar: security
summary: Access stays scoped.
when: [scope]
covers: [scope]
decisions:
  - id: fail-closed
    date: 2026-12-19
    status: accepted
    decision: Every gate fails closed.
    rejected:
      - option: Fail open.
        why: Leaks rows.
`)
	write(t, root, "primitives/scope/primitive.yml", `primitive: scope
summary: Access scope.
code:
  - pkg/scope/
invariants:
  - id: inv-example
    rule: Example invariant.
    enforced_by:
      - test: pkg/scope.TestExample
  - id: inv-property
    rule: Property invariant.
    enforced_by:
      - test: pkg/scope.TestExample
      - property: pkg/scope.FuzzReadScope
  - id: inv-exhaustive
    rule: Exhaustive invariant.
    enforced_by:
      - test: pkg/scope.TestExample
      - exhaustive: pkg/scope.TestExhaustiveGate
  - id: inv-model
    rule: Model invariant.
    enforced_by:
      - model: pkg/scope.TestModelLifecycle
  - id: inv-judged
    rule: Judged invariant.
    judge: Does this break?
`)

	c, parseFindings, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if len(parseFindings) != 0 {
		t.Fatalf("parse findings: %v", parseFindings)
	}
	if findings := c.Lint(); len(findings) != 0 {
		t.Fatalf("unexpected lint findings: %v", findings)
	}

	rep, ok := c.Assurance("")
	if !ok {
		t.Fatal("Assurance(\"\") returned false")
	}
	if rep.Total != 5 || rep.Formal != 1 || rep.Property != 2 || rep.Example != 1 || rep.Judged != 1 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if rep.ByKind[KindExhaustive] != 1 || rep.ByKind[KindModel] != 1 || rep.ByKind[KindProperty] != 1 || rep.ByKind[KindTest] != 3 {
		t.Fatalf("unexpected by_kind: %+v", rep.ByKind)
	}

	nsRep, ok := c.Assurance("security")
	if !ok || nsRep.Total != 5 || nsRep.Formal != 1 || nsRep.Property != 2 {
		t.Fatalf("north star assurance = (%+v, %v)", nsRep, ok)
	}
	pRep, ok := c.Assurance("scope")
	if !ok || pRep.Total != 5 || pRep.Property != 2 {
		t.Fatalf("primitive assurance = (%+v, %v)", pRep, ok)
	}
	if _, ok := c.Assurance("missing"); ok {
		t.Fatal("expected unknown target to return false")
	}
	assertFuzzRejectedOutsideProperty(t, root)
}

func assertFuzzRejectedOutsideProperty(t *testing.T, root string) {
	t.Helper()
	for _, kind := range []string{KindTest, KindExhaustive, KindModel} {
		write(t, root, "primitives/scope/primitive.yml", "primitive: scope\nsummary: Access scope.\ncode:\n  - pkg/scope/\ninvariants:\n  - id: bad-fuzz\n    rule: Fuzz only allowed on property.\n    enforced_by:\n      - "+kind+": pkg/scope.FuzzReadScope\n")
		got := strings.Join(lint(t, root), "\n")
		want := kind + " FuzzReadScope is a Fuzz function; only property accepts Fuzz*"
		if !strings.Contains(got, want) {
			t.Fatalf("kind %s: expected %q, got: %s", kind, want, got)
		}
	}
}
