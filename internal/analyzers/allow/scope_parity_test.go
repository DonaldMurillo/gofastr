package allow

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
)

type scopeCase struct {
	Name      string   `json:"name"`
	Lines     []string `json:"lines"`
	Covered   []int    `json:"covered"`
	Uncovered []int    `json:"uncovered"`
}

// TestAllowScopeParity is one half of the parity test for the allow-scope
// twin; framework/contracts.TestAllowScopeParity reads the same table.
func TestAllowScopeParity(t *testing.T) {
	raw, err := os.ReadFile("../names/testdata/allow_scope.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []scopeCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			src := []byte(strings.ReplaceAll(strings.Join(tc.Lines, "\n"), "RULE", "discardeddecode"))
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			pass := &analysis.Pass{
				Fset:     fset,
				Files:    []*ast.File{f},
				ReadFile: func(string) ([]byte, error) { return src, nil },
			}
			got := collect(pass, "discardeddecode")
			for _, line := range tc.Covered {
				if !got[lineKey{"a.go", line}] {
					t.Errorf("line %d not covered", line)
				}
			}
			for _, line := range tc.Uncovered {
				if got[lineKey{"a.go", line}] {
					t.Errorf("line %d covered", line)
				}
			}
		})
	}
}
