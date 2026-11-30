package contracts

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestAllowScopeParity is one half of the parity test for the allow-scope
// twin; internal/analyzers/allow.TestAllowScopeParity reads the same table.
func TestAllowScopeParity(t *testing.T) {
	raw, err := os.ReadFile("../../internal/analyzers/names/testdata/allow_scope.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name      string   `json:"name"`
		Lines     []string `json:"lines"`
		Covered   []int    `json:"covered"`
		Uncovered []int    `json:"uncovered"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	rule, ok := LookupRule(RuleHTMLConcat)
	if !ok {
		t.Fatal("no rule " + RuleHTMLConcat)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			src := strings.ReplaceAll(strings.Join(tc.Lines, "\n"), "RULE", RuleHTMLConcat)
			_, sup := probePass(t, map[string]string{"a.go": src})
			covered := func(line int) bool {
				for _, s := range sup.byFile["a.go"] {
					if s.covers(rule, line) {
						return true
					}
				}
				return false
			}
			for _, line := range tc.Covered {
				if !covered(line) {
					t.Errorf("line %d not covered", line)
				}
			}
			for _, line := range tc.Uncovered {
				if covered(line) {
					t.Errorf("line %d covered", line)
				}
			}
		})
	}
}
