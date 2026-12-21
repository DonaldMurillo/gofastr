package primitives

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
