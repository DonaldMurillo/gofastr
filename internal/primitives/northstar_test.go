package primitives

import (
	"strings"
	"testing"
)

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
	root := fixture(t, validPrimitive)
	write(t, root, "primitives/northstars/security.yml", validNorthStar)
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
