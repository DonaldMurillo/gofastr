package primitives

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDiffRulesPreservesDecisionReasons(t *testing.T) {
	for _, rel := range []string{"primitives/store/primitive.yml", "primitives/northstars/tooling.yml"} {
		before := validPrimitive
		if strings.Contains(rel, "northstars") {
			before = "northstar: tooling\nsummary: Tooling.\nwhen: [tools]\ncovers: [store]\n" + before[strings.Index(before, "decisions:\n"):]
		}
		for _, tc := range []struct {
			name, old, replacement string
			want                   bool
		}{
			{"changed revisit condition", "Reads outnumber writes.", "Writes outnumber reads.", true},
			{"changed rejected reason", "It was slow.", "It was fast.", true},
			{"added alternative", "    revisit_if:", "      - option: Another way.\n        why: More work.\n    revisit_if:", false},
			{"added first revisit condition", "    revisit_if: Reads outnumber writes.\n", "", false},
		} {
			t.Run(rel+"/"+tc.name, func(t *testing.T) {
				after := strings.Replace(before, tc.old, tc.replacement, 1)
				prev, next := before, after
				if tc.name == "added first revisit condition" {
					prev, next = after, before
				}
				assertDecisionDiff(t, rel, prev, next, tc.want)
			})
		}
	}
}

func assertDecisionDiff(t *testing.T, rel, before, after string, want bool) {
	t.Helper()
	got := DiffRules(rel, []byte(before), []byte(after))
	if !want && len(got) != 0 {
		t.Fatalf("additive decision change reported: %+v", got)
	}
	if want && (len(got) != 1 || got[0].Kind != "decision" || got[0].ID != "new-way" || got[0].Change != "edited") {
		t.Fatalf("existing decision reason change not reported: %+v", got)
	}
}

func TestLintTestFilenamePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, prefix string
		wantMissing  bool
	}{
		{".hidden_test.go", "", true},
		{"_hidden_test.go", "", true},
		{"order_windows_test.go", "", false},
		{"order_test.go", "//go:build specialguard\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, validPrimitive)
			body, err := os.ReadFile(filepath.Join(root, "pkg/store/store_test.go"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(root, "pkg/store/store_test.go")); err != nil {
				t.Fatal(err)
			}
			write(t, root, "pkg/store/"+tc.name, tc.prefix+string(body))
			// Keep the twin site valid independently of the enforcing filename.
			write(t, root, "pkg/store/store_test.go", "package store\n")
			findings := lint(t, root)
			missing := slices.ContainsFunc(findings, func(f string) bool {
				return strings.Contains(f, "test TestOrder does not exist")
			})
			if missing != tc.wantMissing {
				t.Fatalf("filename %s: missing=%t, want %t; findings: %v", tc.name, missing, tc.wantMissing, findings)
			}
		})
	}
}
