package check

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// TestAllowScopeParity is the core-ui third of the parity test for the
// allow-scope twin: framework/contracts and internal/analyzers/allow read
// the same table. Each source runs through allowedLines twice, from the
// Go comments and from the JavaScript ones.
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
	const rule = "runtimeprose"
	for _, tc := range cases {
		src := strings.ReplaceAll(strings.Join(tc.Lines, "\n"), "RULE", rule)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for reader, comments := range map[string][]markerComment{
			"go": goComments(fset, file, []byte(src)),
			"js": jsComments(newJSSource("a.js", src)),
		} {
			t.Run(tc.Name+"/"+reader, func(t *testing.T) {
				got := allowedLines(comments, rule)
				for _, line := range tc.Covered {
					if !got[line] {
						t.Errorf("line %d not covered", line)
					}
				}
				for _, line := range tc.Uncovered {
					if got[line] {
						t.Errorf("line %d covered", line)
					}
				}
			})
		}
	}
}
